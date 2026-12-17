// Command admin manages admin accounts from the server's host, for making
// the first admin and for recovering when none can sign in (PROTOCOL.md
// §18.2, §18.4).
//
//	admin invite [-admin] [-url base] <email>   invite someone; prints the link, and emails it where the server has email
//	admin list                                  list the admins
//	admin promote <email>                       make an account an admin
//	admin demote <email>                        make an admin an ordinary user again
//	admin enable <email>                        re-enable a disabled account
//
// It reads the same POSTGRES_*, INVITATION_TTL and email settings
// (SMTP_*, MAIL_DIR, PUBLIC_URL) as the server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"gorm.io/gorm"

	"gosync/internal/api/dto"
	"gosync/internal/api/middleware"
	"gosync/internal/api/service"
	"gosync/internal/config"
	"gosync/internal/database"
	"gosync/internal/mail"
	"gosync/internal/models"
)

const usage = `usage: gosync-admin <command>

  invite [-admin] [-url base] <email>
                    invite someone and print the link that makes their
                    account, and email it where the server has email;
                    -admin makes it an admin's, and -url is the web UI's
                    address (default PUBLIC_URL, else http://localhost:8000)
  list              list the admins
  promote <email>   make an account an admin
  demote <email>    make an admin an ordinary user again
  enable <email>    re-enable a disabled account`

func main() {
	if err := run(); err != nil {
		slog.Error("gosync-admin failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	command, args := os.Args[1], os.Args[2:]
	inviteFlags := flag.NewFlagSet("invite", flag.ContinueOnError)
	inviteFlags.SetOutput(io.Discard)
	asAdmin := inviteFlags.Bool("admin", false, "")
	baseURL := inviteFlags.String("url", "", "")
	if command == "invite" {
		if err := inviteFlags.Parse(args); err != nil {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		args = inviteFlags.Args()
	}
	wantArgs := map[string]int{"invite": 1, "list": 0, "promote": 1, "demote": 1, "enable": 1}
	n, known := wantArgs[command]
	if !known || len(args) != n {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := config.Load(); err != nil {
		return err
	}
	db, err := database.Open(ctx, config.Get().DatabaseURL())
	if err != nil {
		return err
	}
	defer database.Close(db)
	db = db.WithContext(ctx)

	switch command {
	case "invite":
		return invite(ctx, db, args[0], *asAdmin, *baseURL)
	case "list":
		return list(db)
	case "promote":
		return setRole(db, args[0], "admin")
	case "demote":
		return setRole(db, args[0], "user")
	default: // enable
		return enable(db, args[0])
	}
}

func list(db *gorm.DB) error {
	var admins []struct {
		Email      string
		Name       string
		DisabledAt *time.Time
	}
	if err := db.Raw(`SELECT email, name, disabled_at FROM users WHERE role = 'admin' ORDER BY email`).
		Scan(&admins).Error; err != nil {
		return err
	}
	if len(admins) == 0 {
		fmt.Println("No admins. Invite one with: gosync-admin invite -admin <email>")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, a := range admins {
		state := ""
		if a.DisabledAt != nil {
			state = "disabled"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", a.Email, a.Name, state)
	}
	return w.Flush()
}

// invite makes an invitation, replacing any for the same email, and
// prints its link. The link carries the token, which isn't stored.
func invite(ctx context.Context, db *gorm.DB, email string, asAdmin bool, baseURL string) error {
	in := dto.NewInvitation{Email: email, Role: models.UserRoleUser}
	if asAdmin {
		in.Role = models.UserRoleAdmin
	}
	cfg := config.Get()
	if baseURL == "" {
		baseURL = cfg.PublicURL()
	}
	if baseURL == "" {
		baseURL = "http://localhost:8000"
	}
	var mailer *service.Email
	if cfg.EmailEnabled() {
		if err := cfg.ValidateEmail(); err != nil {
			return err
		}
		sender, err := mail.FromConfig(cfg)
		if err != nil {
			return err
		}
		mailer = service.NewEmail(sender, cfg.PublicURL(), middleware.MemoryLimits())
	}
	link, err := service.NewInvitationService(db, cfg.InvitationTTL(), mailer).Create(ctx, nil, in)
	if err != nil {
		return err
	}
	as := "an account"
	if asAdmin {
		as = "an admin account"
	}
	fmt.Printf("Invited %s to make %s. This link works once, until %s:\n\n  %s/#/invite/%s\n\n",
		link.Invitation.Email, as, link.Invitation.ExpiresAt.Format("2 Jan 2006 15:04 MST"),
		strings.TrimRight(baseURL, "/"), link.Token)
	switch {
	case link.Emailed:
		fmt.Printf("Emailed it to %s too.\n", link.Invitation.Email)
	case mailer != nil:
		fmt.Println("Couldn't email it (see the warning above): pass the link on yourself.")
	}
	fmt.Println("Open it in a browser to choose a name and password. Inviting the same email again replaces the link.")
	return nil
}

var errNoAccount = errors.New("no account has this email")

func setRole(db *gorm.DB, email, role string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	return db.Transaction(func(tx *gorm.DB) error {
		if role != "admin" {
			// As the API does: keep at least one active admin.
			var others int64
			if err := tx.Raw(`
				SELECT count(*) FROM (
					SELECT id FROM users WHERE role = 'admin' AND disabled_at IS NULL FOR NO KEY UPDATE
				) a WHERE a.id NOT IN (SELECT id FROM users WHERE email = ?)`, email).Scan(&others).Error; err != nil {
				return err
			}
			if others == 0 {
				return errors.New("this would leave no active admin; promote another account first")
			}
		}
		res := tx.Exec(`UPDATE users SET role = ?, updated_at = now() WHERE email = ?`, role, email)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errNoAccount
		}
		fmt.Printf("%s is now %s.\n", email, map[string]string{"admin": "an admin", "user": "an ordinary user"}[role])
		return nil
	})
}

func enable(db *gorm.DB, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	res := db.Exec(`UPDATE users SET disabled_at = NULL, updated_at = now() WHERE email = ?`, email)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errNoAccount
	}
	fmt.Printf("%s is enabled.\n", email)
	return nil
}
