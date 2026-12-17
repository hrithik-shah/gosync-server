package router_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"gosync/internal/api/dto"
	"gosync/internal/api/payload"
	"gosync/internal/testutil"
)

func wantTags(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if got == nil || !slices.Equal(got, want) {
		t.Fatalf("%s tags %q, want %q", what, got, want)
	}
}

func tagBody(add []string, remove ...string) map[string]any {
	body := map[string]any{}
	if add != nil {
		body["add"] = add
	}
	if remove != nil {
		body["remove"] = remove
	}
	return body
}

// child finds an item in a directory listing.
func child(t *testing.T, l *lib, dirID, name string) dto.ChildEntry {
	t.Helper()
	var page dto.ChildPage
	l.do("GET", "/directories/"+dirID+"/children", nil).Want(t, 200).JSON(t, &page)
	for _, e := range page.Entries {
		if (e.Directory != nil && e.Directory.Name == name) || (e.File != nil && e.File.Name == name) {
			return e
		}
	}
	t.Fatalf("%s not listed", name)
	return dto.ChildEntry{}
}

func itemTags(t *testing.T, l *lib) string {
	t.Helper()
	var out payload.ItemTagsResponse
	l.do("GET", "/item-tags", nil).Want(t, 200).JSON(t, &out)
	parts := make([]string, len(out.Tags))
	for i, u := range out.Tags {
		parts[i] = fmt.Sprintf("%s:%d", u.Name, u.Count)
	}
	return strings.Join(parts, " ")
}

func TestTags(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	l := newLib(t, srv, "tags@example.com")
	docs := l.mkdir(l.u.RootID, "Docs")
	docsID := docs.Directory.ID.String()
	plan := l.createFile(docsID, "plan.txt", "the plan")
	planID := plan.File.ID.String()
	wantTags(t, "new directory", docs.Directory.Tags)
	wantTags(t, "new file", plan.File.Tags)
	tagFile := func(id string, body any, mods ...func(*testutil.Request)) *testutil.Response {
		return l.do("PATCH", "/files/"+id+"/tags", body, mods...)
	}
	tagDir := func(id string, body any, mods ...func(*testutil.Request)) *testutil.Response {
		return l.do("PATCH", "/directories/"+id+"/tags", body, mods...)
	}
	hashBefore, headBefore := l.rootHash(), l.library().HeadSeq

	// Tags are trimmed and kept in the order added; one the item already
	// has, in any case, is skipped. Tagging changes no hash and no
	// updated_seq.
	var fm dto.FileMutation
	tagFile(planID, tagBody([]string{" Work ", "urgent", "WORK"})).Want(t, 200).JSON(t, &fm)
	wantTags(t, "plan.txt", fm.File.Tags, "Work", "urgent")
	if fm.Seq != headBefore+1 || fm.File.UpdatedSeq != plan.File.UpdatedSeq {
		t.Fatalf("seq %d, updated_seq %d; want %d, %d", fm.Seq, fm.File.UpdatedSeq, headBefore+1, plan.File.UpdatedSeq)
	}
	if l.rootHash() != hashBefore {
		t.Fatal("tagging changed the Merkle hash")
	}
	var f dto.File
	l.do("GET", "/files/"+planID, nil).Want(t, 200).JSON(t, &f)
	wantTags(t, "GET plan.txt", f.Tags, "Work", "urgent")
	wantTags(t, "listed plan.txt", child(t, l, docsID, "plan.txt").File.Tags, "Work", "urgent")

	// A tag new to an item takes the library's spelling. NFC is applied.
	var dm dto.DirectoryMutation
	tagDir(docsID, tagBody([]string{"work", "Café"})).Want(t, 200).JSON(t, &dm)
	wantTags(t, "Docs", dm.Directory.Tags, "Work", "Café")
	wantTags(t, "GET Docs", l.dir(docsID).Tags, "Work", "Café")
	wantTags(t, "listed Docs", child(t, l, l.u.RootID, "Docs").Directory.Tags, "Work", "Café")

	// Removing and adding in one request: file_untagged, then
	// file_tagged. Removing a tag the item lacks is skipped.
	tagFile(planID, tagBody([]string{"Done"}, "URGENT", "missing")).Want(t, 200).JSON(t, &fm)
	wantTags(t, "plan.txt", fm.File.Tags, "Work", "Done")
	if fm.Seq != headBefore+4 {
		t.Fatalf("seq %d, want %d", fm.Seq, headBefore+4)
	}
	var page dto.EventPage
	l.do("GET", "/sync/events?after="+jsonNum(headBefore), nil).Want(t, 200).JSON(t, &page)
	var got []string
	for _, e := range page.Events {
		var p struct {
			DirID  *uuid.UUID `json:"dir_id"`
			FileID *uuid.UUID `json:"file_id"`
			Tags   []string   `json:"tags"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		item := "plan"
		if p.DirID != nil {
			item = "Docs"
		}
		got = append(got, e.Type+" "+item+" "+strings.Join(p.Tags, ","))
	}
	want := []string{"file_tagged plan Work,urgent", "dir_tagged Docs Work,Café", "file_untagged plan urgent", "file_tagged plan Done"}
	if !slices.Equal(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}

	// A change that changes nothing writes no event and returns the
	// item's updated_seq.
	head := l.library().HeadSeq
	tagFile(planID, tagBody([]string{"done"}, "nope")).Want(t, 200).JSON(t, &fm)
	if fm.Seq != plan.File.UpdatedSeq || l.library().HeadSeq != head {
		t.Fatal("a change that changed nothing wrote an event")
	}

	// The library's tags in use, most used first.
	if got := itemTags(t, l); got != "Work:2 Café:1 Done:1" {
		t.Fatalf("item tags %q", got)
	}

	// Tags stay with a deleted item, which can't be tagged and leaves the
	// counts until it's restored.
	l.do("DELETE", "/directories/"+docsID, nil).Want(t, 200)
	tagFile(planID, tagBody([]string{"x"})).Expect(t, 409, "file_deleted")
	tagDir(docsID, tagBody([]string{"x"})).Expect(t, 409, "directory_deleted")
	if got := itemTags(t, l); got != "" {
		t.Fatalf("item tags with everything deleted %q", got)
	}
	l.do("POST", "/directories/"+docsID+"/restore", nil).Want(t, 200).JSON(t, &dm)
	wantTags(t, "restored Docs", dm.Directory.Tags, "Work", "Café")
	wantTags(t, "restored plan.txt", child(t, l, docsID, "plan.txt").File.Tags, "Work", "Done")

	// The root is the library: tag that instead.
	tagDir(l.u.RootID, tagBody([]string{"x"})).Expect(t, 400, "invalid_target")

	// Bad tags and requests.
	tagFile(planID, tagBody([]string{"  "})).Expect(t, 400, "invalid_tag")
	tagFile(planID, tagBody([]string{"a,b"})).Expect(t, 400, "invalid_tag")
	tagFile(planID, tagBody([]string{"a\tb"})).Expect(t, 400, "invalid_tag")
	tagFile(planID, tagBody([]string{strings.Repeat("é", 33)})).Expect(t, 400, "invalid_tag")
	tagFile(planID, tagBody([]string{"Keep"}, "keep")).Expect(t, 400, "invalid_tag")
	tagFile(planID, tagBody([]string{""}), invalid).Expect(t, 400, "invalid_tag")
	tagFile(planID, map[string]any{}, invalid).Expect(t, 400, "invalid_request")
	tagFile(planID, tagBody(make([]string, 33)), invalid).Expect(t, 400, "invalid_request")
	tagFile(planID, tagBody([]string{"x"}), noDevice, invalid).Expect(t, 400, "missing_device_id")
	tagFile(uuid.NewString(), tagBody([]string{"x"})).Expect(t, 404, "not_found")
	tagFile(docsID, tagBody([]string{"x"})).Expect(t, 404, "not_found")
	tagDir(planID, tagBody([]string{"x"})).Expect(t, 404, "not_found")

	// At most 32 tags on one item.
	many := make([]string, 30)
	for i := range many {
		many[i] = fmt.Sprintf("t%02d", i)
	}
	tagFile(planID, tagBody(many)).Want(t, 200).JSON(t, &fm)
	if len(fm.File.Tags) != 32 {
		t.Fatalf("%d tags, want 32", len(fm.File.Tags))
	}
	tagFile(planID, tagBody([]string{"one more"})).Expect(t, 400, "invalid_tag")
	tagFile(planID, tagBody([]string{"one more"}, "t00")).Want(t, 200)

	l.invariants()
}

func TestLibraryTagsAndRoles(t *testing.T) {
	t.Parallel()
	srv := testutil.NewServer(t)
	alice := newLib(t, srv, "alice-tags@example.com")
	bob := newLib(t, srv, "bob-tags@example.com")
	carol := newLib(t, srv, "carol-tags@example.com")
	addMember(alice, alice.u.LibraryID, "bob-tags@example.com", "writer").Want(t, 201)
	addMember(alice, alice.u.LibraryID, "carol-tags@example.com", "reader").Want(t, 201)
	as := func(other *lib) *lib {
		in := &lib{t: t, srv: srv, u: alice.u, device: other.device}
		in.u.Access = other.u.Access
		return in
	}
	bobIn, carolIn := as(bob), as(carol)
	notes := alice.createFile(alice.u.RootID, "notes.txt", "hi")
	notesPath := "/files/" + notes.File.ID.String() + "/tags"

	// Owners tag the library, which writes no event; every member sees
	// its tags.
	head := alice.library().HeadSeq
	var info payload.LibraryInfo
	alice.do("PATCH", "/tags", tagBody([]string{"Family", "photos", "family"}), noDevice).Want(t, 200).JSON(t, &info)
	wantTags(t, "library", info.Tags, "Family", "photos")
	if alice.library().HeadSeq != head {
		t.Fatal("tagging the library wrote an event")
	}
	for _, l := range []*lib{alice, bob, carol} {
		for _, listed := range libraries(l) {
			if listed.ID == alice.u.LibraryID {
				wantTags(t, "listed library", listed.Tags, "Family", "photos")
			} else {
				wantTags(t, "another library", listed.Tags)
			}
		}
	}
	alice.do("PATCH", "/tags", tagBody(nil, "PHOTOS")).Want(t, 200).JSON(t, &info)
	wantTags(t, "library", info.Tags, "Family")

	// Writers tag files but not the library; readers see tags but change
	// none.
	bobIn.do("PATCH", "/tags", tagBody([]string{"x"})).Expect(t, 403, "forbidden")
	bobIn.do("PATCH", notesPath, tagBody([]string{"todo"})).Want(t, 200)
	carolIn.do("PATCH", notesPath, tagBody([]string{"mine"})).Expect(t, 403, "forbidden")
	carolIn.do("PATCH", "/tags", tagBody([]string{"mine"})).Expect(t, 403, "forbidden")
	var f dto.File
	carolIn.do("GET", "/files/"+notes.File.ID.String(), nil).Want(t, 200).JSON(t, &f)
	wantTags(t, "notes.txt as seen by a reader", f.Tags, "todo")
	if got := itemTags(t, carolIn); got != "todo:1" {
		t.Fatalf("item tags %q", got)
	}

	// Strangers learn nothing.
	stranger := newLib(t, srv, "dave-tags@example.com")
	as(stranger).do("PATCH", notesPath, tagBody([]string{"x"})).Expect(t, 404, "not_found")
	as(stranger).do("GET", "/item-tags", nil).Expect(t, 404, "not_found")
}
