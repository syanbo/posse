package files

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReadResourceDirLinks(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	root := filepath.Join(base, "root")
	alias := filepath.Join(base, "alias")
	drafts := filepath.Join(root, "notes", "drafts")
	write(t, filepath.Join(drafts, "draft.md"), "draft")
	for path, target := range map[string]string{
		alias:                          root,
		filepath.Join(root, "nested"):  drafts,
		filepath.Join(root, "outside"): outside,
	} {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		path string
		want []Entry
	}{
		{".", []Entry{{Name: "nested", Link: drafts, Dir: true}, {Name: "notes", Dir: true}, {Name: "outside", Link: outside}}},
		{"nested", []Entry{{Name: "draft.md"}}},
		{"nested/..", []Entry{{Name: "drafts", Dir: true}}},
	} {
		got, stamp, err := ReadResourceDir(context.Background(), alias, tc.path)
		if err != nil || !stamp.Mode.IsDir() || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("listing %q = %v, %+v, %v; want %v", tc.path, got, stamp, err, tc.want)
		}
	}
	for _, path := range []string{"outside", "outside/..", "../root"} {
		got, stamp, err := ReadResourceDir(context.Background(), alias, path)
		if !errors.Is(err, ErrResourcePath) || got != nil || stamp != (Stamp{}) {
			t.Errorf("listing %q = %v, %+v, %v", path, got, stamp, err)
		}
	}
}

func TestReadResourceDirChanged(t *testing.T) {
	for _, tc := range []struct {
		name     string
		at       int
		swapRoot bool
	}{
		{"before-open", 2, false},
		{"while-listing", 3, false},
		{"root-replaced", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			alias := filepath.Join(t.TempDir(), "skill")
			write(t, filepath.Join(root, "docs", "old"), "old")
			write(t, filepath.Join(outside, "docs", "other"), "other")
			if err := os.Symlink(root, alias); err != nil {
				t.Fatal(err)
			}
			ctx := &rangeStepContext{Context: t.Context(), at: tc.at, do: func() {
				path, target := filepath.Join(root, "docs"), filepath.Join(outside, "docs")
				if tc.swapRoot {
					path, target = alias, outside
				}
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}}
			got, stamp, err := ReadResourceDir(ctx, alias, "docs")
			if ctx.step < tc.at || err == nil || got != nil || stamp != (Stamp{}) {
				t.Fatalf("changed directory returned %v, %+v, %v", got, stamp, err)
			}
		})
	}
}
