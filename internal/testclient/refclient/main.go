// Command refclient drives the reference sync client (internal/testclient)
// over stdin and stdout, so clients in other languages can test that they
// converge with it on a real server. It is a test tool: nothing ships it.
//
// Each line of stdin is one JSON command; each line of stdout is its
// result:
//
//	{"op":"mkdir","parent":"<uuid>","name":"docs"}
//	{"ok":true,"result":"<new uuid>"}
//
//	{"op":"edit","id":"<uuid>","content":"<base64>"}
//	{"ok":false,"code":"precondition_failed","error":"..."}
//
// Ops: sync, mkdir, create, edit, update (name and/or parent), delete,
// snapshot, root_hash, items, heads, download, find. Content travels as
// base64.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"

	"gosync/internal/testclient"
)

type command struct {
	Op      string  `json:"op"`
	ID      string  `json:"id"`
	Parent  *string `json:"parent"`
	Name    *string `json:"name"`
	Content string  `json:"content"`
	Version string  `json:"version"`
	Path    string  `json:"path"`
}

type reply struct {
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Code   string `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

func main() {
	server := flag.String("server", "http://localhost:8080", "server root URL")
	token := flag.String("token", "", "access token")
	library := flag.String("library", "", "library ID")
	root := flag.String("root", "", "library root directory ID")
	device := flag.String("device", "", "registered device ID")
	squash := flag.Duration("squash-window", testclient.DefaultSquashWindow, "squash window; 0 turns squashing off")
	flag.Parse()

	ids := make([]uuid.UUID, 3)
	for i, s := range []string{*library, *root, *device} {
		id, err := uuid.Parse(s)
		if err != nil {
			fmt.Fprintln(os.Stderr, "refclient: -library, -root and -device must be UUIDs")
			os.Exit(2)
		}
		ids[i] = id
	}
	c := testclient.New(*server, *token, ids[0], ids[1], ids[2])
	c.SquashWindow = *squash

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 64<<20)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var cmd command
		var r reply
		if err := json.Unmarshal(in.Bytes(), &cmd); err != nil {
			r = reply{Code: "bad_command", Error: err.Error()}
		} else {
			r = run(c, cmd)
		}
		if err := out.Encode(r); err != nil {
			os.Exit(1)
		}
	}
}

func run(c *testclient.Client, cmd command) reply {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result, err := do(ctx, c, cmd)
	if err != nil {
		code := testclient.Code(err)
		if code == "" {
			code = "client_error"
		}
		return reply{Code: code, Error: err.Error()}
	}
	return reply{OK: true, Result: result}
}

func do(ctx context.Context, c *testclient.Client, cmd command) (any, error) {
	id := func() (uuid.UUID, error) { return uuid.Parse(cmd.ID) }
	content := func() (string, error) {
		b, err := base64.StdEncoding.DecodeString(cmd.Content)
		return string(b), err
	}
	switch cmd.Op {
	case "sync":
		return c.Sync(ctx)
	case "mkdir", "create":
		if cmd.Parent == nil || cmd.Name == nil {
			return nil, errors.New("parent and name are required")
		}
		parent, err := uuid.Parse(*cmd.Parent)
		if err != nil {
			return nil, err
		}
		if cmd.Op == "mkdir" {
			return c.Mkdir(ctx, parent, *cmd.Name)
		}
		data, err := content()
		if err != nil {
			return nil, err
		}
		return c.CreateFile(ctx, parent, *cmd.Name, data)
	case "edit":
		f, err := id()
		if err != nil {
			return nil, err
		}
		data, err := content()
		if err != nil {
			return nil, err
		}
		return nil, c.Edit(ctx, f, data)
	case "update":
		x, err := id()
		if err != nil {
			return nil, err
		}
		var parent *uuid.UUID
		if cmd.Parent != nil {
			p, err := uuid.Parse(*cmd.Parent)
			if err != nil {
				return nil, err
			}
			parent = &p
		}
		return nil, c.Update(ctx, x, cmd.Name, parent)
	case "delete":
		x, err := id()
		if err != nil {
			return nil, err
		}
		return nil, c.Delete(ctx, x)
	case "snapshot":
		return c.Snapshot(), nil
	case "root_hash":
		return c.RootHash().String(), nil
	case "items":
		dirs, files := c.Items()
		return map[string][]uuid.UUID{"dirs": dirs, "files": files}, nil
	case "heads":
		f, err := id()
		if err != nil {
			return nil, err
		}
		return c.Heads(f), nil
	case "download":
		f, err := id()
		if err != nil {
			return nil, err
		}
		v, err := uuid.Parse(cmd.Version)
		if err != nil {
			return nil, err
		}
		data, err := c.Download(ctx, f, v)
		return base64.StdEncoding.EncodeToString(data), err
	case "find":
		x, ok := c.Find(cmd.Path)
		if !ok {
			return nil, &testclient.APIError{Status: 404, Code: "not_found", Body: cmd.Path}
		}
		return x, nil
	}
	return nil, fmt.Errorf("unknown op %q", cmd.Op)
}
