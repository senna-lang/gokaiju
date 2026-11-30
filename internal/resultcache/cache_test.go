package resultcache

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/senna-lang/gokaiju/internal/mutant"
)

func candidate(t *testing.T) *Entry {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Entry{Schema: Schema, Adapter: Adapter, Identity: Identity{Root: root, Module: "example.test/cache", Package: "example.test/cache/p", Fixed: Digest("fixed"), Plan: []Mutation{{File: "p/p.go", ID: 1, Line: 3, Column: 10, Type: mutant.ArithmeticBase, Original: "+", Replacement: "-", Mode: mutant.Fallback}}}, Inputs: []Input{{Op: "getenv", Path: "GODEBUG", Digest: envDigest(nil, "GODEBUG")}}, Statuses: []mutant.Status{mutant.Lived}}
}

func TestEntryRoundTripAndFullIdentity(t *testing.T) {
	s := Store{Root: t.TempDir()}
	e := candidate(t)
	if err := s.Save(e); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Load(e.Identity)
	if err != nil || !reflect.DeepEqual(got, e) {
		t.Fatalf("round trip: %#v, %v", got, err)
	}
	info, err := os.Stat(s.path(e.Identity))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("entry permissions: %v, %v", info, err)
	}
	for name, change := range map[string]func(*Identity){
		"fixed":       func(id *Identity) { id.Fixed = Digest("changed") },
		"replacement": func(id *Identity) { id.Plan[0].Replacement = "*" },
		"id":          func(id *Identity) { id.Plan[0].ID++ },
		"mode":        func(id *Identity) { id.Plan[0].Mode = mutant.Embedded },
		"selection":   func(id *Identity) { id.Plan = nil },
	} {
		t.Run(name, func(t *testing.T) {
			id := e.Identity
			id.Plan = append([]Mutation(nil), id.Plan...)
			change(&id)
			got, _, err := s.Load(id)
			if err != nil || got != nil {
				t.Fatalf("foreign identity reused: %#v, %v", got, err)
			}
		})
	}
}

func TestInvalidEntriesAreMisses(t *testing.T) {
	s := Store{Root: t.TempDir()}
	e := candidate(t)
	if err := s.Save(e); err != nil {
		t.Fatal(err)
	}
	original, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{"truncated": []byte(`{"schema":1`), "trailing": append(append([]byte(nil), original...), []byte(` {}`)...), "oversized": []byte(strings.Repeat(" ", MaxEntryBytes+1))}
	for name, alter := range map[string]func(*Entry){
		"schema": func(e *Entry) { e.Schema++ }, "adapter": func(e *Entry) { e.Adapter = "future" },
		"status": func(e *Entry) { e.Statuses[0] = "UNKNOWN" }, "timeout": func(e *Entry) { e.Statuses[0] = mutant.TimedOut },
		"missing row": func(e *Entry) { e.Statuses = nil }, "missing input": func(e *Entry) { e.Inputs = nil },
		"duplicate row": func(e *Entry) {
			e.Identity.Plan = append(e.Identity.Plan, e.Identity.Plan[0])
			e.Statuses = append(e.Statuses, e.Statuses[0])
		},
		"duplicate input": func(e *Entry) { e.Inputs = append(e.Inputs, e.Inputs[0]) },
		"bad digest":      func(e *Entry) { e.Inputs[0].Digest = "abc" },
	} {
		var copy Entry
		if err := json.Unmarshal(original, &copy); err != nil {
			t.Fatal(err)
		}
		alter(&copy)
		cases[name], err = json.Marshal(copy)
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(s.path(e.Identity), data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, _, err := s.Load(e.Identity)
			if err != nil || got != nil {
				t.Fatalf("invalid entry admitted: %#v, %v", got, err)
			}
		})
	}
}

func TestConcurrentWritersPublishWholeEntries(t *testing.T) {
	s := Store{Root: t.TempDir()}
	e := candidate(t)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			copy := *e
			copy.Statuses = []mutant.Status{mutant.Lived}
			if i%2 == 0 {
				copy.Statuses[0] = mutant.Killed
			}
			if err := s.Save(&copy); err != nil {
				t.Errorf("save: %v", err)
			}
			if got, _, err := s.Load(e.Identity); err != nil || got == nil {
				t.Errorf("read partial: %#v, %v", got, err)
			}
		}(i)
	}
	wg.Wait()
	// An abandoned writer's own temporary file is never an entry or removed
	// by another writer.
	abandoned := filepath.Join(filepath.Dir(s.path(e.Identity)), ".entry-abandoned")
	if err := os.WriteFile(abandoned, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abandoned); err != nil {
		t.Fatal("another writer's temporary file removed", err)
	}
}

func TestStorageFailureDoesNotManufactureEntry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := Store{Root: root}
	e := candidate(t)
	if err := s.Save(e); err == nil {
		t.Fatal("save into a file succeeded")
	}
	if got, _, err := s.Load(e.Identity); got != nil || err == nil {
		t.Fatalf("storage error: %#v %v", got, err)
	}
}

func TestCacheRootRejectsSymlinkIntoModule(t *testing.T) {
	module := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(outside, "link")
	if err := os.Symlink(module, link); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{module, filepath.Join(module, "new", "cache"), filepath.Join(link, "new", "cache")} {
		if _, err := ResolveRoot(root, module); err != ErrInsideModule {
			t.Fatalf("accepted inside cache %s: %v", root, err)
		}
	}
	if _, err := ResolveRoot(filepath.Join(outside, "new", "cache"), module); err != nil {
		t.Fatal(err)
	}
}

func TestRootResolvesSymlinkBeforeParentTraversal(t *testing.T) {
	module := t.TempDir()
	child := filepath.Join(module, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	raw := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "new-cache"
	if _, err := ResolveRoot(raw, module); err != ErrInsideModule {
		t.Fatalf("symlink/.. path into module accepted: %v", err)
	}
}
