package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"io"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSMTP is just enough of an SMTP server to receive one message per
// connection: STARTTLS or TLS from the start, AUTH PLAIN, and DATA.
type fakeSMTP struct {
	t         *testing.T
	ln        net.Listener
	cert      tls.Certificate
	implicit  bool // TLS from the start
	starttls  bool // offer STARTTLS
	mu        sync.Mutex
	auth      string // the decoded AUTH PLAIN of the last session
	from, to  string
	data      string
	sawTLS    bool
	wg        sync.WaitGroup
	closeOnce sync.Once
}

func newFakeSMTP(t *testing.T, implicit, starttls bool) *fakeSMTP {
	t.Helper()
	cert := selfSigned(t)
	var ln net.Listener
	var err error
	if implicit {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSMTP{t: t, ln: ln, cert: cert, implicit: implicit, starttls: starttls}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() { defer s.wg.Done(); s.serve(c) }()
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); s.wg.Wait() })
	return s
}

func (s *fakeSMTP) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	secure := s.implicit
	r, w := bufio.NewReader(c), bufio.NewWriter(c)
	say := func(line string) { _, _ = w.WriteString(line + "\r\n"); _ = w.Flush() }
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch verb {
		case "EHLO", "HELO":
			if s.starttls && !secure {
				say("250-fake")
				say("250-STARTTLS")
				say("250 AUTH PLAIN")
			} else {
				say("250-fake")
				say("250 AUTH PLAIN")
			}
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{s.cert}})
			if err := tc.Handshake(); err != nil {
				return
			}
			c, secure = tc, true
			r, w = bufio.NewReader(tc), bufio.NewWriter(tc)
		case "AUTH":
			parts := strings.Fields(line)
			raw, _ := base64.StdEncoding.DecodeString(parts[len(parts)-1])
			s.mu.Lock()
			s.auth = string(raw)
			s.mu.Unlock()
			say("235 ok")
		case "MAIL":
			s.mu.Lock()
			s.from, s.sawTLS = line, secure
			s.mu.Unlock()
			say("250 ok")
		case "RCPT":
			s.mu.Lock()
			s.to = line
			s.mu.Unlock()
			say("250 ok")
		case "DATA":
			say("354 go on")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			s.mu.Lock()
			s.data = b.String()
			s.mu.Unlock()
			say("250 queued")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 what")
		}
	}
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func trusting(t *testing.T, cert tls.Certificate) *tls.Config {
	t.Helper()
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return &tls.Config{RootCAs: pool}
}

func readBody(t *testing.T, data string) (*mail.Message, string) {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(data))
	if err != nil {
		t.Fatalf("not an email: %v\n%s", err, data)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatal(err)
	}
	return msg, string(body)
}

func TestSMTPModes(t *testing.T) {
	long := strings.Repeat("a long line, with ünïcode, ", 20) + "\nhttps://example.com/#/verify/" + strings.Repeat("x", 120)
	for _, tc := range []struct {
		name               string
		mode               string
		implicit, starttls bool
		login              bool
	}{
		{"starttls with login", "starttls", false, true, true},
		{"tls from the start", "tls", true, false, true},
		{"plain, no login", "none", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeSMTP(t, tc.implicit, tc.starttls)
			cfg := SMTPConfig{
				Host: "127.0.0.1", Port: srv.port(), From: "gosync <noreply@example.com>", TLS: tc.mode,
				TLSConfig: trusting(t, srv.cert),
			}
			if tc.login {
				cfg.Username, cfg.Password = "mailer", "secret"
			}
			s, err := NewSMTP(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Send(context.Background(), Message{To: "Ada@Example.com", Subject: "Confirm — your address", Body: long}); err != nil {
				t.Fatal(err)
			}
			srv.mu.Lock()
			defer srv.mu.Unlock()
			if srv.sawTLS != (tc.mode != "none") {
				t.Errorf("sent over TLS = %v, want %v", srv.sawTLS, tc.mode != "none")
			}
			if want := "\x00mailer\x00secret"; tc.login && srv.auth != want {
				t.Errorf("AUTH PLAIN = %q, want %q", srv.auth, want)
			}
			if !tc.login && srv.auth != "" {
				t.Errorf("logged in without credentials: %q", srv.auth)
			}
			if srv.from != "MAIL FROM:<noreply@example.com>" || !strings.HasPrefix(srv.to, "RCPT TO:<Ada@Example.com>") {
				t.Errorf("envelope = %q, %q", srv.from, srv.to)
			}
			for _, l := range strings.Split(srv.data, "\r\n") {
				if len(l) > 998 {
					t.Fatalf("a line of %d bytes", len(l))
				}
			}
			msg, body := readBody(t, srv.data)
			subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
			if subject != "Confirm — your address" {
				t.Errorf("subject = %q", subject)
			}
			if body = strings.TrimSuffix(strings.ReplaceAll(body, "\r\n", "\n"), "\n"); body != long {
				t.Errorf("body = %q", body)
			}
			if msg.Header.Get("From") != `"gosync" <noreply@example.com>` || msg.Header.Get("Message-Id") == "" {
				t.Errorf("headers = %v", msg.Header)
			}
		})
	}
}

func TestSMTPNeedsSTARTTLSWhenAskedFor(t *testing.T) {
	srv := newFakeSMTP(t, false, false)
	s, err := NewSMTP(SMTPConfig{Host: "127.0.0.1", Port: srv.port(), From: "noreply@example.com", TLS: "starttls"})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Send(context.Background(), Message{To: "a@example.com", Subject: "x", Body: "y"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v, want one about STARTTLS", err)
	}
	if srv.data != "" {
		t.Error("sent in the clear anyway")
	}
}

func TestSMTPRejectsUntrustedCertificate(t *testing.T) {
	srv := newFakeSMTP(t, false, true)
	s, _ := NewSMTP(SMTPConfig{Host: "127.0.0.1", Port: srv.port(), From: "noreply@example.com", TLS: "starttls"})
	if err := s.Send(context.Background(), Message{To: "a@example.com", Subject: "x", Body: "y"}); err == nil {
		t.Fatal("sent to a server with an untrusted certificate")
	}
}

func TestSMTPTimesOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			time.Sleep(3 * time.Second) // never greets
		}
	}()
	s, _ := NewSMTP(SMTPConfig{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, From: "noreply@example.com",
		TLS: "none", Timeout: 200 * time.Millisecond})
	start := time.Now()
	if err := s.Send(context.Background(), Message{To: "a@example.com", Subject: "x", Body: "y"}); err == nil {
		t.Fatal("no error from a silent server")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestBuildRejectsHeaderInjection(t *testing.T) {
	from, _ := mail.ParseAddress("noreply@example.com")
	if _, err := Build(from, Message{To: "a@example.com\r\nBcc: b@example.com", Subject: "x"}, time.Now()); err == nil {
		t.Error("accepted a recipient with a line break")
	}
	b, err := Build(from, Message{To: "a@example.com", Subject: "hi\r\nBcc: b@example.com", Body: "x"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := readBody(t, string(b))
	if msg.Header.Get("Bcc") != "" {
		t.Error("the subject added a header")
	}
}

func TestDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mail")
	d, err := NewDir(dir, "gosync <noreply@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"first", "second"} {
		if err := d.Send(context.Background(), Message{To: "ada@example.com", Subject: subject, Body: "code 123456"}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, entries[1].Name()))
	if want := "From: \"gosync\" <noreply@example.com>\nTo: ada@example.com\nSubject: second\n\ncode 123456"; string(b) != want {
		t.Errorf("file = %q", b)
	}
}
