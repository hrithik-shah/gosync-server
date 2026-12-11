package merkle

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
)

// vectors mirrors api/testdata/merkle_vectors.json, the shared test
// vectors every implementation must pass (PROTOCOL.md §5.3).
type vectors struct {
	Scheme string `json:"scheme"`
	Cases  []struct {
		Name     string            `json:"name"`
		Kind     string            `json:"kind"`
		Expected string            `json:"expected"`
		Content  map[string]string `json:"content"`
		Heads    []struct {
			VersionID   string `json:"version_id"`
			ContentHash string `json:"content_hash"`
		} `json:"heads"`
		Entries []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Name string `json:"name"`
			Hash string `json:"hash"`
		} `json:"entries"`
	} `json:"cases"`
}

func mustHash(t *testing.T, s string) Hash {
	t.Helper()
	h, err := ParseHash(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestVectors(t *testing.T) {
	raw, err := os.ReadFile("../../api/testdata/merkle_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.Scheme != Scheme {
		t.Fatalf("vectors are for %q, package implements %q", v.Scheme, Scheme)
	}
	if len(v.Cases) == 0 {
		t.Fatal("no test vectors")
	}

	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var got Hash
			switch c.Kind {
			case "file":
				heads := make([]Head, len(c.Heads))
				for i, h := range c.Heads {
					heads[i] = Head{VersionID: uuid.MustParse(h.VersionID), ContentHash: mustHash(t, h.ContentHash)}
					if text, ok := c.Content[h.VersionID]; ok {
						if Hash(sha256.Sum256([]byte(text))) != heads[i].ContentHash {
							t.Fatalf("content_hash of %s doesn't match its content", h.VersionID)
						}
					}
				}
				got = FileHash(heads)
			case "directory":
				entries := make([]Entry, len(c.Entries))
				for i, e := range c.Entries {
					kind := KindDirectory
					if e.Kind == "file" {
						kind = KindFile
					}
					entries[i] = Entry{Kind: kind, ID: uuid.MustParse(e.ID), Name: e.Name, Hash: mustHash(t, e.Hash)}
				}
				got = DirHash(entries)
			default:
				t.Fatalf("unknown kind %q", c.Kind)
			}
			if got.String() != c.Expected {
				t.Errorf("hash = %s, want %s", got, c.Expected)
			}
		})
	}
}

func TestEmptyDirHash(t *testing.T) {
	const want = "093f931703155bc6bf1c13039ffdb49856410b2b359c93cab8e52059073ecef9" // PROTOCOL.md §5.1
	if EmptyDirHash.String() != want {
		t.Errorf("EmptyDirHash = %s, want %s", EmptyDirHash, want)
	}
}

func TestHashesDontDependOnInputOrder(t *testing.T) {
	a := Entry{Kind: KindFile, ID: uuid.New(), Name: "a", Hash: EmptyDirHash}
	b := Entry{Kind: KindDirectory, ID: uuid.New(), Name: "b", Hash: EmptyDirHash}
	if DirHash([]Entry{a, b}) != DirHash([]Entry{b, a}) {
		t.Error("DirHash depends on entry order")
	}

	in := []Entry{b, a}
	_ = DirHash(in)
	if in[0] != b {
		t.Error("DirHash reordered its argument")
	}
}

func TestParseHash(t *testing.T) {
	for _, bad := range []string{"", "abc", EmptyDirHash.String()[:63] + "G", "093F931703155BC6BF1C13039FFDB49856410B2B359C93CAB8E52059073ECEF9"} {
		if _, err := ParseHash(bad); err == nil {
			t.Errorf("ParseHash(%q) succeeded", bad)
		}
	}
}
