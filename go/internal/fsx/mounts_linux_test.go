//go:build linux

package fsx

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMountPointsUnderAnswersInTheCallersTerms. mountinfo names mount points
// by their real path, and the staging tree a caller names may be reached
// through a symlink — a ~/.cache that links to /tmp is the common one — so
// the comparison has to resolve the caller's path and the answer has to come
// back under the path as given. /proc is the mount point every system that
// can answer at all has, since the answer is read from it.
func TestMountPointsUnderAnswersInTheCallersTerms(t *testing.T) {
	t.Parallel()
	link := filepath.Join(t.TempDir(), "proc-link")
	if err := os.Symlink("/proc", link); err != nil {
		t.Fatal(err)
	}
	mps, ok, err := MountPointsUnder(link)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Skip("/proc/self/mountinfo cannot be read here")
	}
	if len(mps) == 0 || mps[0] != link {
		t.Fatalf("MountPointsUnder(%s -> /proc) = %q, want %s first", link, mps, link)
	}

	plain := t.TempDir()
	if mps, ok, err := MountPointsUnder(plain); err != nil || !ok || len(mps) != 0 {
		t.Errorf("MountPointsUnder(%s) = %q, %v, %v; want no mount points", plain, mps, ok, err)
	}
	missing := filepath.Join(plain, "not-yet")
	if mps, ok, err := MountPointsUnder(missing); err != nil || !ok || len(mps) != 0 {
		t.Errorf("MountPointsUnder(%s) = %q, %v, %v; want no mount points", missing, mps, ok, err)
	}
}

// TestUnescapeMountinfo covers the kernel's escaping of the characters that
// would break the line apart, and leaves anything that is not a whole escape
// as it is.
func TestUnescapeMountinfo(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`/plain/path`:             "/plain/path",
		`/with\040space`:          "/with space",
		`/tab\011and\012newline`:  "/tab\tand\nnewline",
		`/back\134slash`:          `/back\slash`,
		`/not\777a-byte`:          `/not\777a-byte`,
		`/short\04`:               `/short\04`,
		`/trailing\`:              `/trailing\`,
		`/not\08octal`:            `/not\08octal`,
		`\134040stays-one-escape`: `\040stays-one-escape`,
	} {
		if got := unescapeMountinfo(in); got != want {
			t.Errorf("unescapeMountinfo(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestParseMountinfoKeepsNonSpaceWhitespace pins the field split on literal
// ASCII spaces. Linux's mangle_path escapes only space, tab, newline and
// backslash in /proc/self/mountinfo, so CR, VT, FF and non-ASCII spaces such
// as U+00A0 or U+202F arrive verbatim in fields 3 (mount root) and 4 (mount
// point). strings.Fields splits on every unicode.IsSpace rune, shifting
// fields[4] onto the tail of the mount root or truncating the mount point so
// freshDiscDir's bind-mount guard misses the mount.
func TestParseMountinfoKeepsNonSpaceWhitespace(t *testing.T) {
	t.Parallel()
	const (
		dir  = "/staging/discs/disc01"
		real = "/real/staging/discs/disc01"
	)
	for _, tc := range []struct {
		name string
		line string
		want []string
	}{
		{
			name: "U+00A0 in mount root (field 3) does not shift field 4",
			line: "466 315 0:67 /src/a\u00a0b /real/staging/discs/disc01 rw,noatime - ext4 /dev/sda1 rw\n",
			want: []string{dir},
		},
		{
			name: "U+202F in mount root (field 3) does not shift field 4",
			line: "466 315 0:67 /src/Shot\u202fPM /real/staging/discs/disc01/sub rw - ext4 /dev/sda1 rw\n",
			want: []string{filepath.Join(dir, "sub")},
		},
		{
			name: "CR, VT and FF in mount root (field 3) do not shift field 4",
			line: "466 315 0:67 /src/a\rb\vc\fd /real/staging/discs/disc01 rw - ext4 /dev/sda1 rw\n",
			want: []string{dir},
		},
		{
			name: "U+00A0 in mount point (field 4) is kept intact",
			line: "466 315 0:67 / /real/staging/discs/disc01/a\u00a0b rw - ext4 /dev/sda1 rw\n",
			want: []string{filepath.Join(dir, "a\u00a0b")},
		},
		{
			name: "CR in mount point (field 4) is kept intact",
			line: "466 315 0:67 / /real/staging/discs/disc01/has\rcr rw - ext4 /dev/sda1 rw\n",
			want: []string{filepath.Join(dir, "has\rcr")},
		},
		{
			name: "escaped space in mount point still decodes",
			line: "466 315 0:67 / /real/staging/discs/disc01/with\\040space rw - ext4 /dev/sda1 rw\n",
			want: []string{filepath.Join(dir, "with space")},
		},
		{
			name: "unrelated mount point is ignored",
			line: "466 315 0:67 /src/a\u00a0b /other/mount rw - ext4 /dev/sda1 rw\n",
			want: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMountinfo(strings.NewReader(tc.line), dir, real)
			if err != nil {
				t.Fatalf("parseMountinfo: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("parseMountinfo() = %q, want %q", got, tc.want)
			}
		})
	}
}
