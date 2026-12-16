package restore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jzbz/brb/internal/agecrypt"
)

// assertNoForgedLine checks that no rendered status line starts with a forged
// marker injected after an embedded newline.
func assertNoForgedLine(t *testing.T, output, forged string) {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == strings.TrimSpace(forged) {
			t.Errorf("embedded newline split diagnostic onto a forged status line %q:\n%s", line, output)
		}
	}
}

func TestEscapeLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"plain", "disc01.squashfs.age", "disc01.squashfs.age"},
		{"newline", "a\nb", `a\nb`},
		{"carriage return", "a\rb", `a\rb`},
		{"crlf", "a\r\nb", `a\r\nb`},
		{"invalid utf-8 preserved", "bad\xff\nname", "bad\xff\\nname"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := escapeLine(tc.in); got != tc.want {
				t.Errorf("escapeLine(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestEmbeddedNewlinesCannotForgeStatusLines verifies that untrusted on-disc
// names, symlink targets, SHA512SUMS basenames, and staged sidecar parity names
// with embedded newlines cannot split Printer diagnostics onto a forged second
// status line.
func TestEmbeddedNewlinesCannotForgeStatusLines(t *testing.T) {
	const forged = "  ok disc 1 verified"

	t.Run("disc filenames during ingest", func(t *testing.T) {
		e := newEnv(t)
		mp := t.TempDir()
		data := filepath.Join(mp, dataDir)
		if err := os.MkdirAll(data, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, encName(1)), []byte("img\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		evilData := "evil\n" + forged + ".bin"
		evilPart := "evil\n" + forged + ".part"
		for _, nm := range []string{evilData, evilPart} {
			if err := os.WriteFile(filepath.Join(data, nm), []byte("x\n"), 0o600); err != nil {
				t.Skipf("filesystem rejected newline in filename: %v", err)
			}
		}
		// Add a damaged sidecar for evilData so discSidecarSum formats the name.
		if err := os.WriteFile(filepath.Join(data, evilData+sumExt), []byte("not a valid sum\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		e.ui.SetAssumeYes(true)
		if err := Ingest(context.Background(), e.opts(), mp); err != nil {
			t.Fatalf("Ingest: %v\n%s", err, e.log())
		}
		out := e.log()
		assertNoForgedLine(t, out, forged)
		if !strings.Contains(out, `evil\n`+forged+`.bin`) {
			t.Errorf("expected escaped data filename in ingest log:\n%s", out)
		}
		if !strings.Contains(out, `evil\n`+forged+`.part`) {
			t.Errorf("expected escaped staging-own filename in ingest log:\n%s", out)
		}
	})

	t.Run("symlink target in discEntry", func(t *testing.T) {
		mp := t.TempDir()
		target := "/tmp/real\n" + forged
		if err := os.Symlink(target, filepath.Join(mp, agecrypt.SumsName)); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(mp)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		_, err = discEntry(root, agecrypt.SumsName)
		if err == nil {
			t.Fatal("discEntry accepted a symlink")
		}
		assertNoForgedLine(t, err.Error(), forged)
		if !strings.Contains(err.Error(), `/tmp/real\n`+forged) {
			t.Errorf("discEntry error did not escape symlink target:\n%s", err.Error())
		}
	})

	t.Run("SHA512SUMS ambiguous basename in discSums", func(t *testing.T) {
		e := newEnv(t)
		mp := t.TempDir()
		h1 := strings.Repeat("a", 128)
		h2 := strings.Repeat("b", 128)
		// GNU escaped SHA512SUMS entries whose base name contains a newline.
		body := "\\" + h1 + `  ./a/evil\n` + forged + "\n" +
			"\\" + h2 + `  ./b/evil\n` + forged + "\n"
		if err := os.WriteFile(filepath.Join(mp, agecrypt.SumsName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(mp)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		_ = e.opts().discSums(root, mp)
		out := e.log()
		assertNoForgedLine(t, out, forged)
		if !strings.Contains(out, `evil\n`+forged) {
			t.Errorf("expected escaped ambiguous base name in discSums warning:\n%s", out)
		}
	})

	t.Run("VerifyDisc mismatch name", func(t *testing.T) {
		e := newEnv(t)
		mp := verifyDiscDir(t)
		evil := "evil\n" + forged + ".txt"
		evilPath := filepath.Join(mp, dataDir, evil)
		if err := os.WriteFile(evilPath, []byte("good\n"), 0o600); err != nil {
			t.Skipf("filesystem rejected newline in filename: %v", err)
		}
		if err := agecrypt.WriteSums(context.Background(), mp, filepath.Join(mp, agecrypt.SumsName)); err != nil {
			t.Fatal(err)
		}
		// Corrupt the file so VerifyDisc emits a mismatch warning for it.
		if err := os.WriteFile(evilPath, []byte("corrupt\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := VerifyDisc(context.Background(), e.opts(), 1, mp)
		if err == nil {
			t.Fatal("VerifyDisc succeeded on a corrupted file")
		}
		out := e.log()
		assertNoForgedLine(t, out, forged)
		if !strings.Contains(out, `evil\n`+forged+`.txt`) {
			t.Errorf("expected escaped mismatch name in VerifyDisc output:\n%s", out)
		}
	})

	t.Run("copyRobustly read error", func(t *testing.T) {
		e := newEnv(t)
		evil := "evil\n" + forged + ".age"
		src := filepath.Join(t.TempDir(), evil)
		dst := filepath.Join(e.cfg.Dirs().Enc, evil)
		// Missing src triggers *readError in copyStream -> copyRobustly Warn.
		_, err := e.opts().copyRobustly(context.Background(), src, dst)
		if err == nil {
			t.Fatal("copyRobustly succeeded on missing source")
		}
		out := e.log()
		assertNoForgedLine(t, out, forged)
		if !strings.Contains(out, `evil\n`+forged+`.age`) {
			t.Errorf("expected escaped filename in copyRobustly warning:\n%s", out)
		}
	})

	t.Run("sidecarRepairHint staged name", func(t *testing.T) {
		e := newEnv(t)
		encDir := e.cfg.Dirs().Enc
		if err := os.MkdirAll(encDir, 0o700); err != nil {
			t.Fatal(err)
		}
		evil := sidecarsStem + "-disc01\n" + forged + par2Ext
		if err := os.WriteFile(filepath.Join(encDir, evil), []byte("par2"), 0o600); err != nil {
			t.Skipf("filesystem rejected newline in filename: %v", err)
		}
		hint := e.opts().sidecarRepairHint(0)
		assertNoForgedLine(t, hint, forged)
		if !strings.Contains(hint, sidecarsStem+`-disc01\n`+forged+par2Ext) {
			t.Errorf("sidecarRepairHint did not escape staged sidecar name:\n%s", hint)
		}
	})
}
