package agecrypt

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

// sha512 of the fixed inputs used below, as reported by GNU sha512sum.
const (
	sumHelloWorld = "db3974a97f2407b7cae1ae637c0030687a11913274d578492558e39c16c017de84eacdc8c62fe34ee4e12b4b1428817f09b6a2760c3f8a664ceae94d2434a593"
	sumEmpty      = "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e"
	sumPayload    = "d64446d19541544b1ff4b689a0b1bcd2ed3e17cfebd0bebd07fc7d43ee94ff0063ccf8988478e11bb390b89b26f3c4c3f529883ea298a5bbf3599ecc9db08f60"
)

func mustIdentity(t *testing.T) *age.X25519Identity {
	t.Helper()
	id, err := GenerateIdentity()
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	return id
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestSumFileKnownVectors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name string
		data string
		want string
	}{
		{"hello world", "hello world\n", sumHelloWorld},
		{"empty", "", sumEmpty},
		{"payload", "brb test payload", sumPayload},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_"))
			writeFile(t, p, []byte(tc.data))
			got, err := SumFile(t.Context(), p)
			if err != nil {
				t.Fatalf("SumFile: %v", err)
			}
			if got != tc.want {
				t.Errorf("SumFile = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestSumFileLargeInput(t *testing.T) {
	// Exercises the multi-chunk path of copyCtx.
	dir := t.TempDir()
	buf := make([]byte, copyBufSize*2+12345)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("rand: %v", err)
	}
	p := filepath.Join(dir, "big")
	writeFile(t, p, buf)

	got, err := SumFile(t.Context(), p)
	if err != nil {
		t.Fatalf("SumFile: %v", err)
	}
	want, err := hashReader(t.Context(), bytes.NewReader(buf))
	if err != nil {
		t.Fatalf("hashReader: %v", err)
	}
	if got != want {
		t.Errorf("SumFile = %s, want %s", got, want)
	}
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)

	plainData := []byte("brb test payload")
	src := filepath.Join(dir, "disc01.squashfs")
	enc := filepath.Join(dir, "disc01.squashfs.age")
	writeFile(t, src, plainData)

	var prog bytes.Buffer
	sums, err := Encrypt(t.Context(), src, enc, []age.Recipient{id.Recipient()}, &prog)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if sums.Plain != sumPayload {
		t.Errorf("Sums.Plain = %s, want %s", sums.Plain, sumPayload)
	}
	if prog.Len() != len(plainData) {
		t.Errorf("progress saw %d bytes, want %d", prog.Len(), len(plainData))
	}
	if _, err := os.Stat(enc + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("partial file survived a successful encryption: %v", err)
	}

	// The recorded ciphertext hash must be the hash of the file on disc.
	onDisc, err := SumFile(t.Context(), enc)
	if err != nil {
		t.Fatalf("SumFile: %v", err)
	}
	if onDisc != sums.Cipher {
		t.Errorf("Sums.Cipher = %s, but file hashes to %s", sums.Cipher, onDisc)
	}

	out := filepath.Join(dir, "back.squashfs")
	got, err := Decrypt(t.Context(), enc, out, []age.Identity{id}, nil)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got != sums.Plain {
		t.Errorf("Decrypt sum = %s, want %s", got, sums.Plain)
	}
	back, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read decrypted: %v", err)
	}
	if !bytes.Equal(back, plainData) {
		t.Errorf("round trip changed the data: %q", back)
	}
}

func TestEncryptLargeRoundTrip(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	data := make([]byte, copyBufSize+7)
	if _, err := rand.Read(data); err != nil {
		t.Fatalf("rand: %v", err)
	}
	src := filepath.Join(dir, "big")
	writeFile(t, src, data)

	enc := filepath.Join(dir, "big.age")
	sums, err := Encrypt(t.Context(), src, enc, []age.Recipient{id.Recipient()}, nil)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	out := filepath.Join(dir, "big.back")
	got, err := Decrypt(t.Context(), enc, out, []age.Identity{id}, nil)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got != sums.Plain {
		t.Errorf("plaintext hash changed across the round trip")
	}
	back, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(back, data) {
		t.Error("round trip changed the data")
	}
}

func TestEncryptMultipleRecipients(t *testing.T) {
	dir := t.TempDir()
	ids := []*age.X25519Identity{mustIdentity(t), mustIdentity(t), mustIdentity(t)}
	recs := make([]age.Recipient, 0, len(ids))
	for _, id := range ids {
		recs = append(recs, id.Recipient())
	}
	src := filepath.Join(dir, "in")
	writeFile(t, src, []byte("hello world\n"))
	enc := filepath.Join(dir, "in.age")

	sums, err := Encrypt(t.Context(), src, enc, recs, nil)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if sums.Plain != sumHelloWorld {
		t.Errorf("Sums.Plain = %s, want %s", sums.Plain, sumHelloWorld)
	}
	for i, id := range ids {
		var buf bytes.Buffer
		if err := DecryptTo(t.Context(), enc, &buf, []age.Identity{id}); err != nil {
			t.Fatalf("recipient %d could not decrypt: %v", i, err)
		}
		if buf.String() != "hello world\n" {
			t.Errorf("recipient %d got %q", i, buf.String())
		}
	}

	// An unrelated identity must not be able to read it.
	stranger := mustIdentity(t)
	if err := DecryptTo(t.Context(), enc, io.Discard, []age.Identity{stranger}); err == nil {
		t.Error("an unlisted identity decrypted the file")
	}
}

func TestEncryptNoRecipients(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in")
	writeFile(t, src, []byte("x"))
	if _, err := Encrypt(t.Context(), src, filepath.Join(dir, "out.age"), nil, nil); !errors.Is(err, ErrNoRecipients) {
		t.Fatalf("Encrypt without recipients: %v, want ErrNoRecipients", err)
	}
	if _, err := Decrypt(t.Context(), src, filepath.Join(dir, "out"), nil, nil); !errors.Is(err, ErrNoIdentities) {
		t.Fatalf("Decrypt without identities: %v, want ErrNoIdentities", err)
	}
}

func TestEncryptCancelledContextLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	src := filepath.Join(dir, "in")
	// Several chunks, so cancellation lands mid-stream.
	writeFile(t, src, bytes.Repeat([]byte("a"), copyBufSize*3))
	enc := filepath.Join(dir, "in.age")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cancel as soon as the first chunk has been written.
	prog := writerFunc(func(p []byte) (int, error) {
		cancel()
		return len(p), nil
	})

	_, err := Encrypt(ctx, src, enc, []age.Recipient{id.Recipient()}, prog)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Encrypt: %v, want context.Canceled", err)
	}
	for _, p := range []string{enc, enc + ".part"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after cancellation (err=%v)", p, err)
		}
	}
}

func TestDecryptCancelledContextLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	src := filepath.Join(dir, "in")
	writeFile(t, src, bytes.Repeat([]byte("b"), copyBufSize*3))
	enc := filepath.Join(dir, "in.age")
	if _, err := Encrypt(t.Context(), src, enc, []age.Recipient{id.Recipient()}, nil); err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	prog := writerFunc(func(p []byte) (int, error) {
		cancel()
		return len(p), nil
	})
	out := filepath.Join(dir, "out")
	if _, err := Decrypt(ctx, enc, out, []age.Identity{id}, prog); !errors.Is(err, context.Canceled) {
		t.Fatalf("Decrypt: %v, want context.Canceled", err)
	}
	for _, p := range []string{out, out + ".part"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists after cancellation (err=%v)", p, err)
		}
	}
}

func TestDecryptTruncatedCiphertext(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	src := filepath.Join(dir, "in")
	writeFile(t, src, bytes.Repeat([]byte("c"), 200000))
	enc := filepath.Join(dir, "in.age")
	if _, err := Encrypt(t.Context(), src, enc, []age.Recipient{id.Recipient()}, nil); err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	data, err := os.ReadFile(enc)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	writeFile(t, enc, data[:len(data)-64])

	out := filepath.Join(dir, "out")
	if _, err := Decrypt(t.Context(), enc, out, []age.Identity{id}, nil); err == nil {
		t.Fatal("a truncated ciphertext decrypted without error")
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("truncated decryption left %s behind (err=%v)", out, err)
	}
}

func TestIdentityAndRecipientFiles(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	keyPath := filepath.Join(dir, "keys", "identity.txt")

	if err := WriteIdentityFile(keyPath, id); err != nil {
		t.Fatalf("WriteIdentityFile: %v", err)
	}
	fi, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o400 {
		t.Errorf("identity mode = %o, want 400", got)
	}
	if err := WriteIdentityFile(keyPath, id); err == nil {
		t.Error("WriteIdentityFile overwrote an existing file")
	}

	ids, err := ParseIdentityFile(keyPath)
	if err != nil {
		t.Fatalf("ParseIdentityFile: %v", err)
	}
	if len(ids) != 1 {
		t.Fatalf("got %d identities, want 1", len(ids))
	}
	parsed, ok := ids[0].(*age.X25519Identity)
	if !ok {
		t.Fatalf("identity has type %T, want *age.X25519Identity", ids[0])
	}
	if parsed.String() != id.String() {
		t.Error("round-tripped identity differs")
	}

	recPath := filepath.Join(dir, "keys", "recipients.txt")
	if err := AppendRecipient(recPath, id.Recipient().String()); err != nil {
		t.Fatalf("AppendRecipient: %v", err)
	}
	// A file with no trailing newline must not glue two keys together.
	writeFile(t, recPath, []byte(id.Recipient().String()))
	second := mustIdentity(t)
	if err := AppendRecipient(recPath, second.Recipient().String()); err != nil {
		t.Fatalf("AppendRecipient: %v", err)
	}
	recs, err := ParseRecipientsFile(recPath)
	if err != nil {
		t.Fatalf("ParseRecipientsFile: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d recipients, want 2", len(recs))
	}

	if err := AppendRecipient(recPath, "not-an-age-key"); err == nil {
		t.Error("AppendRecipient accepted a non-key")
	}
	if err := AppendRecipient(recPath, "age1foo\nage1bar"); err == nil {
		t.Error("AppendRecipient accepted a multi-line value")
	}
}

func TestParseRecipientsFileIgnoresCommentsAndBlanks(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	p := filepath.Join(dir, "recipients.txt")
	writeFile(t, p, []byte("# a comment\n\n"+id.Recipient().String()+"\n\n"))
	recs, err := ParseRecipientsFile(p)
	if err != nil {
		t.Fatalf("ParseRecipientsFile: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("got %d recipients, want 1", len(recs))
	}

	empty := filepath.Join(dir, "empty.txt")
	writeFile(t, empty, []byte("# nothing here\n"))
	if _, err := ParseRecipientsFile(empty); err == nil {
		t.Error("a recipients file with no keys was accepted")
	}
	if _, err := ParseRecipientsFile(filepath.Join(dir, "missing.txt")); err == nil {
		t.Error("a missing recipients file was accepted")
	}
}

// writerFunc adapts a function to io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestWriteEncryptedIdentityFile covers the rescue key's storage: a container
// only the passphrase opens, mode 0400, and — the property the whole design
// exists for — no plaintext identity anywhere on disk.
func TestWriteEncryptedIdentityFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rescue-identity.txt.age")
	id := mustIdentity(t)
	const pass = "correct horse battery staple"

	if err := WriteEncryptedIdentityFile(path, id, pass); err != nil {
		t.Fatalf("WriteEncryptedIdentityFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o400 {
		t.Errorf("mode = %04o, want 0400", perm)
	}

	// Nothing in the directory holds the secret in the clear — not the
	// container, not a stray temporary file beside it.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		if bytes.Contains(b, []byte("AGE-SECRET-KEY-")) {
			t.Errorf("%s holds a plaintext identity", e.Name())
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("age-encryption.org/v1")) {
		t.Errorf("container does not start with the age header: %q", raw[:min(len(raw), 32)])
	}

	// The passphrase, and only the passphrase, opens it.
	sid, err := age.NewScryptIdentity(pass)
	if err != nil {
		t.Fatal(err)
	}
	r, err := age.Decrypt(bytes.NewReader(raw), sid)
	if err != nil {
		t.Fatalf("decrypt with the passphrase: %v", err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := age.ParseIdentities(bytes.NewReader(got))
	if err != nil {
		t.Fatalf("what came out is not an age identity: %v", err)
	}
	if len(ids) != 1 || ids[0].(*age.X25519Identity).String() != id.String() {
		t.Errorf("the identity that came back is not the one written")
	}
	if !bytes.Contains(got, []byte("# public key: "+id.Recipient().String())) {
		t.Errorf("container body is not in age-keygen's format:\n%s", got)
	}

	wrong, err := age.NewScryptIdentity("not the passphrase")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := age.Decrypt(bytes.NewReader(raw), wrong); err == nil {
		t.Error("the wrong passphrase decrypted the rescue key")
	}
}

// TestWriteEncryptedIdentityFileRefusals pins the two ways it must not write:
// over a file that is already there, and without a passphrase.
func TestWriteEncryptedIdentityFileRefusals(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rescue-identity.txt.age")
	if err := os.WriteFile(path, []byte("do not touch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteEncryptedIdentityFile(path, mustIdentity(t), "pw"); err == nil {
		t.Error("overwrote an existing rescue identity")
	}
	if b, _ := os.ReadFile(path); string(b) != "do not touch\n" {
		t.Errorf("the existing file was modified: %q", b)
	}

	fresh := filepath.Join(dir, "fresh.age")
	if err := WriteEncryptedIdentityFile(fresh, mustIdentity(t), ""); err == nil {
		t.Error("wrote a rescue identity with an empty passphrase")
	}
	if _, err := os.Stat(fresh); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed write left %s behind", fresh)
	}
}

// createPart, which every encrypt, decrypt and sum-file write goes through,
// must never open through a symlink planted at the .part path: the staging
// directory's default lives under /var/tmp. The link is removed and the
// output lands under the intended name, with the link's target untouched.
func TestCreatePartDoesNotFollowAPlantedSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, []byte("theirs"))
	dst := filepath.Join(dir, "disc01.squashfs")
	if err := os.Symlink(victim, dst+".part"); err != nil {
		t.Fatal(err)
	}
	f, finish, err := createPart(dst, partModePrivate)
	if err != nil {
		t.Fatalf("createPart: %v", err)
	}
	if _, err := f.WriteString("plaintext"); err != nil {
		t.Fatal(err)
	}
	if err := finish(nil); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "theirs" {
		t.Fatalf("the planted symlink was followed: victim holds %q", got)
	}
	if got, _ := os.ReadFile(dst); string(got) != "plaintext" {
		t.Fatalf("dst holds %q, want the written data", got)
	}
	// And a stale .part from an interrupted run is simply replaced, which is
	// what the writer's --resume relies on.
	writeFile(t, dst+".part", []byte("half-written"))
	f, finish, err = createPart(dst, partModePrivate)
	if err != nil {
		t.Fatalf("createPart over a stale .part: %v", err)
	}
	f.WriteString("fresh")
	if err := finish(nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "fresh" {
		t.Fatalf("dst holds %q, want the fresh data", got)
	}
}

// TestParseIdentityFileNeverEchoesTheKey: age up to v1.3.1 reported a line it
// could not place by quoting it back ("unknown identity type: %q"), and in an
// identity file that line is the secret key. Every caller prints the error it
// gets — brb doctor, restore, backup preflight — so a key that failed the
// exact-prefix test only because a paste carried a leading space, or because
// something lowercased it, used to be reproduced in full on stderr and from
// there into scrollback, CI logs and the bug report the operator attaches them
// to. The key still works once either mutation is undone, so no error out of
// this function may contain it, whatever the age version underneath does.
func TestParseIdentityFileNeverEchoesTheKey(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	secret := id.String()

	mutations := []struct {
		name string
		body string
	}{
		{"leading space", " " + secret + "\n"},
		{"leading tab", "\t" + secret + "\n"},
		{"lowercased", strings.ToLower(secret) + "\n"},
		{"stray leading byte", "x" + secret + "\n"},
		{"after a comment and a good key", "# created: whenever\n" + secret + "\n " + secret + "\n"},
	}
	for _, m := range mutations {
		t.Run(m.name, func(t *testing.T) {
			p := filepath.Join(dir, "identity.txt")
			writeFile(t, p, []byte(m.body))
			t.Cleanup(func() { os.Remove(p) })

			_, err := ParseIdentityFile(p)
			if err == nil {
				t.Fatalf("ParseIdentityFile accepted %q", m.body)
			}
			msg := err.Error()
			if strings.Contains(msg, secret) || strings.Contains(strings.ToUpper(msg), secret[:20]) {
				t.Fatalf("the error reproduced the secret key:\n%s", msg)
			}
			if !strings.Contains(msg, p) {
				t.Errorf("the error does not name the file, so the operator cannot find it:\n%s", msg)
			}
		})
	}

	// The redaction must not have been bought by refusing everything: a
	// well-formed file still parses, and the line number is still reported for
	// the one bad line in a file that has several.
	good := filepath.Join(dir, "good.txt")
	writeFile(t, good, []byte("# created: whenever\n# public key: "+id.Recipient().String()+"\n"+secret+"\n"))
	if _, err := ParseIdentityFile(good); err != nil {
		t.Fatalf("ParseIdentityFile on a well-formed file: %v", err)
	}
	multi := filepath.Join(dir, "multi.txt")
	writeFile(t, multi, []byte("# comment\n"+secret+"\n"+mustIdentity(t).String()+"\nnot-a-key\n"))
	_, err := ParseIdentityFile(multi)
	if err == nil {
		t.Fatal("ParseIdentityFile accepted a file with a junk line")
	}
	if !strings.Contains(err.Error(), "line 4") {
		t.Errorf("the error does not point at line 4, the bad one:\n%v", err)
	}

	// An empty file has no line to blame, and must still be an error rather
	// than an identity list of length zero.
	empty := filepath.Join(dir, "empty.txt")
	writeFile(t, empty, nil)
	if ids, err := ParseIdentityFile(empty); err == nil {
		t.Fatalf("ParseIdentityFile accepted an empty file, returning %d identities", len(ids))
	}
}

// TestParseIdentityFileSaysWhenItIsTooLong: age v1.3.2 refuses an identity file
// past 16 MiB where v1.3.1 read the first 16 MiB and dropped every key after
// it. Every line of such a file can be a good key or a comment, so the rescan
// that names a bad line finds none, and the message it falls back on told the
// operator to check the key line for a leading space or a change of case —
// a repair to a key that is fine. The size is the reason, and has to be said.
func TestParseIdentityFileSaysWhenItIsTooLong(t *testing.T) {
	dir := t.TempDir()
	secret := mustIdentity(t).String()
	head := "# created: whenever\n" + secret + "\n"
	pad := func(total int) []byte {
		b := []byte(head)
		for len(b) < total {
			b = append(b, "# padding\n"...)
		}
		b = b[:total]
		b[total-1] = '\n' // the cut lands inside a comment; end it as a line
		return b
	}

	// age's limit is 16 MiB exactly: one byte more is refused, the limit itself
	// still parses. Both sides are pinned, so a change in age shows up here.
	atLimit := filepath.Join(dir, "at-limit.txt")
	writeFile(t, atLimit, pad(1<<24))
	if _, err := ParseIdentityFile(atLimit); err != nil {
		t.Fatalf("ParseIdentityFile refused a file of exactly 16 MiB: %v", err)
	}

	over := filepath.Join(dir, "over.txt")
	writeFile(t, over, pad(1<<24+1))
	_, err := ParseIdentityFile(over)
	if err == nil {
		t.Fatal("ParseIdentityFile accepted a file of 16 MiB and one byte")
	}
	msg := err.Error()
	if !strings.Contains(msg, "longer than the 16 MiB") {
		t.Errorf("the error does not say the file is too long (has age reworded %q?):\n%s", ageIdentitiesTooLong, msg)
	}
	if strings.Contains(msg, "leading space") || strings.Contains(msg, "holds no age identity") {
		t.Errorf("the error sends the operator to repair a key that is fine:\n%s", msg)
	}
	if strings.Contains(strings.ToUpper(msg), secret[:20]) || !strings.Contains(msg, over) {
		t.Errorf("the error must name the file and quote none of it:\n%s", msg)
	}
}

// TestParseRecipientsFileNeverEchoesASecretKey: ParseRecipientsFile passes
// age's message on, because a recipients file holds public keys. But age quotes
// a line that starts like a recipient and then fails to parse, so a secret key
// pasted onto the end of a public key's line — or glued to it, or lowercased —
// came back whole in the error that doctor, backup and init-key print. A secret
// key on a line of its own is the other way it gets there; age v1.3.2 no longer
// quotes that one, and it is pinned here so that stays true.
func TestParseRecipientsFileNeverEchoesASecretKey(t *testing.T) {
	dir := t.TempDir()
	id := mustIdentity(t)
	secret := id.String()
	pub := id.Recipient().String()
	payload := strings.ToUpper(secret[len("AGE-SECRET-KEY-1"):])

	cases := []struct {
		name, body, line string
	}{
		{"after a public key", "# mine\n" + pub + " " + secret + "\n", "line 2"},
		{"lowercased, after a public key", pub + " " + strings.ToLower(secret) + "\n", "line 1"},
		{"glued to a public key", pub + secret + "\n", "line 1"},
		{"on a line of its own", pub + "\n" + secret + "\n", "line 2"},
		{"lowercased, on a line of its own", pub + "\n\n" + strings.ToLower(secret) + "\n", "line 3"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(dir, "recipients.txt")
			writeFile(t, p, []byte(c.body))
			t.Cleanup(func() { os.Remove(p) })

			_, err := ParseRecipientsFile(p)
			if err == nil {
				t.Fatalf("ParseRecipientsFile accepted %q", c.body)
			}
			msg := err.Error()
			if strings.Contains(strings.ToUpper(msg), payload) {
				t.Fatalf("the error reproduced the secret key:\n%s", msg)
			}
			if !strings.Contains(msg, p) || !strings.Contains(msg, c.line) {
				t.Errorf("the error does not name the file and %s:\n%s", c.line, msg)
			}
		})
	}

	// The redaction is for secret keys only: a mistyped public key still gets
	// age's message with the line in it, which is what makes the typo findable.
	typo := filepath.Join(dir, "typo.txt")
	// The last character swapped for another one. Always "x" was no typo at
	// all for the one key in 32 that already ends in x, and the test failed
	// on it; any other character breaks the bech32 checksum, which catches
	// every single substitution.
	sub := "x"
	if strings.HasSuffix(pub, sub) {
		sub = "q"
	}
	bad := pub[:len(pub)-1] + sub
	writeFile(t, typo, []byte(pub+"\n"+bad+"\n"))
	_, err := ParseRecipientsFile(typo)
	if err == nil {
		t.Fatal("ParseRecipientsFile accepted a mistyped public key")
	}
	if !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("a mistyped public key lost age's message:\n%v", err)
	}
}

// TestCheckRecipientAdditionRefusesAMixedSet: age refuses to encrypt to a set
// that mixes post-quantum and classic recipients, and both AppendRecipient and
// ParseRecipientsFile accept such a file happily. init-key only ever mints
// classic keys, so appending one to a post-quantum recipients file used to
// succeed, print "discs built from now on are encrypted to both keys", and
// leave every later backup dying in preflight — beside a rescue container
// init-key then refuses to re-mint. The refusal has to come before anything is
// written.
func TestCheckRecipientAdditionRefusesAMixedSet(t *testing.T) {
	dir := t.TempDir()
	classic := mustIdentity(t)
	pq, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	// A recipients file that does not exist yet is the ordinary first run.
	missing := filepath.Join(dir, "nothing-here.txt")
	if err := CheckRecipientAddition(missing, classic.Recipient().String()); err != nil {
		t.Errorf("CheckRecipientAddition refused a file that does not exist yet: %v", err)
	}

	ok := filepath.Join(dir, "classic.txt")
	writeFile(t, ok, []byte(classic.Recipient().String()+"\n"))
	if err := CheckRecipientAddition(ok, mustIdentity(t).Recipient().String()); err != nil {
		t.Errorf("CheckRecipientAddition refused an all-classic set: %v", err)
	}

	mixed := filepath.Join(dir, "pq.txt")
	writeFile(t, mixed, []byte(pq.Recipient().String()+"\n"))
	err = CheckRecipientAddition(mixed, classic.Recipient().String())
	if err == nil {
		t.Fatal("CheckRecipientAddition accepted adding a classic key to a post-quantum file; age's Encrypt will not")
	}
	if !strings.Contains(err.Error(), mixed) || !strings.Contains(err.Error(), "post-quantum") {
		t.Errorf("the refusal does not say which file or why:\n%v", err)
	}

	// A recipients file nobody can parse is backup preflight's complaint to
	// make, in its own words, about the file rather than about the key.
	junk := filepath.Join(dir, "junk.txt")
	writeFile(t, junk, []byte("this is not a key\n"))
	if err := CheckRecipientAddition(junk, classic.Recipient().String()); err != nil {
		t.Errorf("CheckRecipientAddition turned an unparseable file into its own refusal: %v", err)
	}

	// And the probe itself, over the sets age judges.
	if err := ProbeRecipients([]age.Recipient{classic.Recipient()}); err != nil {
		t.Errorf("ProbeRecipients over one classic key: %v", err)
	}
	if err := ProbeRecipients([]age.Recipient{pq.Recipient()}); err != nil {
		t.Errorf("ProbeRecipients over one post-quantum key: %v", err)
	}
	if err := ProbeRecipients([]age.Recipient{classic.Recipient(), pq.Recipient()}); err == nil {
		t.Error("ProbeRecipients accepted a mixed set")
	}
	if err := ProbeRecipients(nil); !errors.Is(err, ErrNoRecipients) {
		t.Errorf("ProbeRecipients over no keys = %v, want ErrNoRecipients", err)
	}
}

// TestMaxRecipientsIsAgesLimit pins MaxRecipients to the limit enforced by the
// vendored age package. The limit lives in age's internal/format, unexported,
// so a copy of the number is the only way ProbeRecipients can return
// ErrTooManyRecipients before encrypting; an age upgrade that moved it would
// leave the copy quietly wrong in one direction or the other. A file encrypted
// to exactly MaxRecipients copies of one key must encrypt and decrypt, and
// encrypting to one more must be refused by age.Encrypt (v1.4.0+).
func TestMaxRecipientsIsAgesLimit(t *testing.T) {
	id := mustIdentity(t)
	encryptTo := func(n int) ([]byte, error) {
		recs := make([]age.Recipient, n)
		for i := range recs {
			recs[i] = id.Recipient()
		}
		var buf bytes.Buffer
		w, err := age.Encrypt(&buf, recs...)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte("brb")); err != nil {
			return nil, err
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	ct, err := encryptTo(MaxRecipients)
	if err != nil {
		t.Fatalf("age.Encrypt to MaxRecipients=%d recipients: %v — "+
			"the vendored age lowered its limit", MaxRecipients, err)
	}
	if _, err := age.Decrypt(bytes.NewReader(ct), id); err != nil {
		t.Errorf("age cannot decrypt a file encrypted to MaxRecipients=%d recipients: %v — "+
			"the vendored age lowered its limit", MaxRecipients, err)
	}
	if _, err := encryptTo(MaxRecipients + 1); err == nil {
		t.Errorf("age.Encrypt accepted MaxRecipients+1=%d recipients — "+
			"the vendored age raised or dropped its limit; move MaxRecipients with it", MaxRecipients+1)
	}
}

// TestProbeRecipientsRefusesMoreThanAgeCanDecrypt: the probe checks
// MaxRecipients by count so it returns ErrTooManyRecipients — and init-key,
// through CheckRecipientAddition, must not add the key that crosses it.
// Neither refusal may carry the advice about mixing key types, which is a
// different problem.
func TestProbeRecipientsRefusesMoreThanAgeCanDecrypt(t *testing.T) {
	id := mustIdentity(t)
	recs := make([]age.Recipient, MaxRecipients+1)
	for i := range recs {
		recs[i] = id.Recipient()
	}
	if err := ProbeRecipients(recs[:MaxRecipients]); err != nil {
		t.Errorf("ProbeRecipients over %d recipients: %v", MaxRecipients, err)
	}
	err := ProbeRecipients(recs)
	if !errors.Is(err, ErrTooManyRecipients) {
		t.Fatalf("ProbeRecipients over %d recipients = %v, want ErrTooManyRecipients", len(recs), err)
	}

	dir := t.TempDir()
	full := filepath.Join(dir, "recipients.txt")
	writeFile(t, full, []byte(strings.Repeat(id.Recipient().String()+"\n", MaxRecipients)))
	err = CheckRecipientAddition(full, mustIdentity(t).Recipient().String())
	if !errors.Is(err, ErrTooManyRecipients) {
		t.Fatalf("CheckRecipientAddition past the limit = %v, want ErrTooManyRecipients", err)
	}
	if strings.Contains(err.Error(), "post-quantum") || !strings.Contains(err.Error(), full) {
		t.Errorf("the refusal should name the file and leave out the key-mixing advice:\n%v", err)
	}
	short := filepath.Join(dir, "short.txt")
	writeFile(t, short, []byte(strings.Repeat(id.Recipient().String()+"\n", MaxRecipients-1)))
	if err := CheckRecipientAddition(short, mustIdentity(t).Recipient().String()); err != nil {
		t.Errorf("CheckRecipientAddition refused the key that reaches the limit exactly: %v", err)
	}
}

// TestNewKeyFilesSyncTheirDirectories. A key file's fsync makes its bytes
// durable and nothing more: its name, and the name of any directory MkdirAll
// just made for it, are entries one level up, which only a directory fsync
// commits. On FAT mounted without "flush" a crash after init-key reported
// success could lose the identity while the recipients file survived, and
// every later backup was encrypted to a key nobody had. Durability itself is
// not observable from a test, so this checks the calls: every directory from
// the key's own up to the root is synced, and only once the file is complete.
func TestNewKeyFilesSyncTheirDirectories(t *testing.T) {
	var synced []string
	var complete []bool
	var watch string
	old := syncDir
	t.Cleanup(func() { syncDir = old })
	syncDir = func(dir string) {
		synced = append(synced, dir)
		fi, err := os.Stat(watch)
		complete = append(complete, err == nil && fi.Size() > 0)
		old(dir)
	}
	wantAll := func(t *testing.T, path string) {
		t.Helper()
		var want []string
		for d := filepath.Dir(path); ; d = filepath.Dir(d) {
			want = append(want, d)
			if filepath.Dir(d) == d {
				break
			}
		}
		if strings.Join(synced, "\n") != strings.Join(want, "\n") {
			t.Errorf("synced %q, want every directory from the file's up: %q", synced, want)
		}
		for i, ok := range complete {
			if !ok {
				t.Errorf("%s was synced before %s was complete", synced[i], path)
			}
		}
	}
	id := mustIdentity(t)
	// Two levels that do not exist yet, as init-key meets them on a fresh
	// stick: both are MkdirAll's, and both names need committing.
	base := filepath.Join(t.TempDir(), "keys", "brb")

	t.Run("identity", func(t *testing.T) {
		synced, complete = nil, nil
		watch = filepath.Join(base, "identity.txt")
		if err := WriteIdentityFile(watch, id); err != nil {
			t.Fatal(err)
		}
		wantAll(t, watch)
	})
	t.Run("rescue identity", func(t *testing.T) {
		synced, complete = nil, nil
		watch = filepath.Join(base, "rescue-identity.txt.age")
		if err := WriteEncryptedIdentityFile(watch, id, "correct horse"); err != nil {
			t.Fatal(err)
		}
		wantAll(t, watch)
	})
	t.Run("recipients", func(t *testing.T) {
		synced, complete = nil, nil
		watch = filepath.Join(base, "recipients.txt")
		if err := AppendRecipient(watch, id.Recipient().String()); err != nil {
			t.Fatal(err)
		}
		wantAll(t, watch)
	})
}
