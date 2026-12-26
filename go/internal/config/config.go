// Package config loads brb's configuration.
//
// Three layers are combined, each overriding the one before it: the built-in
// defaults, an optional configuration file in the restricted shell subset both
// implementations understand, and the process environment. The file is the same
// file brb.sh sources, so one config drives both implementations; see ParseFile
// for exactly which shell syntax is accepted, and note that anything outside
// that subset is an error rather than something quietly ignored. Only the
// handful of settings a restore needs are read by both — brb.sh is a reader,
// and everything about how a set is BUILT lives here alone.
//
// PRUNE_DIRS and EXCLUDE_MASKS set anywhere replace the defaults rather than
// extending them. A default list an operator cannot switch off is a trap: the
// spelling that would extend it leaves no spelling that empties it.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jzbz/brb/internal/disc"
)

// Config is the complete set of knobs brb exposes. Every field corresponds to
// one upper-case shell variable of the same name in a config file; Keys lists
// the names. brb.sh reads six of them — STAGING, AGE_RECIPIENTS_FILE,
// AGE_IDENTITY, BURNER and the reader-side KEEP_IMAGES and ASSUME_YES — and
// its verify-disc also compares a disc's archive with ARCHIVE_NAME when a
// writer config sets it. The rest shape how a set is written and exist in this
// implementation only.
type Config struct {
	// SourceDir is the tree to back up (SOURCE_DIR).
	SourceDir string
	// ArchiveName names the archive (ARCHIVE_NAME). Load fills it in with
	// "<base(SourceDir)>-YYYY-MM-DD" when it is left empty.
	ArchiveName string
	// Staging is the working directory holding plaintext images while a
	// backup runs (STAGING).
	Staging string
	// AgeRecipientsFile lists the age public keys images are encrypted to
	// (AGE_RECIPIENTS_FILE).
	AgeRecipientsFile string
	// AgeIdentity is the age secret key, needed only to restore (AGE_IDENTITY).
	AgeIdentity string
	// PublicArchive makes a set that deliberately keeps no secret
	// (PUBLIC_ARCHIVE). brb mints a keypair for the archive, encrypts to it as
	// usual, and writes the secret key onto every disc, so the set opens with
	// nothing but the disc in hand.
	//
	// It exists because encryption is a second way to lose an archive: media
	// that outlives the key is still landfill. For a set meant to be readable
	// by a stranger in forty years, that risk can outweigh confidentiality.
	// Nothing else about the format changes — same age container, same par2
	// over the same ciphertext, same readers.
	//
	// The archive keypair is always freshly generated and used for nothing
	// else. AGE_RECIPIENTS_FILE is not consulted, precisely so that turning
	// this on can never publish a key that other archives were encrypted to.
	PublicArchive bool
	// DiscType selects the media capacity (DISC_TYPE).
	DiscType disc.Type
	// DiscCapacityBytes overrides DiscType for unusual media
	// (DISC_CAPACITY_BYTES). 0 means use DiscType.
	DiscCapacityBytes int64
	// Compression is the squashfs compressor (COMPRESSION).
	Compression string
	// CompressionLevel is the compressor level (COMPRESSION_LEVEL). It is
	// only meaningful for zstd, gzip and lzo.
	CompressionLevel int
	// BlockSize is the squashfs data block size (BLOCK_SIZE), e.g. "1M".
	BlockSize string
	// PackRatio is the assumed compressed/raw ratio used to pack discs
	// (PACK_RATIO). 1.00 assumes no compression at all.
	PackRatio float64
	// PackRatioAdapt lets a backup re-estimate PackRatio from the discs it has
	// actually built, in both directions (PACK_RATIO_ADAPT). Off holds the
	// configured value, which is only ever corrected upward by the shrink-retry.
	PackRatioAdapt bool
	// PackRatioWindow is how many recent discs the estimate considers
	// (PACK_RATIO_WINDOW). The worst of a window rather than the last disc
	// alone, so one compressible disc cannot plan an incompressible one.
	PackRatioWindow int
	// PackRatioMargin is the safety factor applied to the measured worst case
	// before it becomes the new ratio (PACK_RATIO_MARGIN).
	PackRatioMargin float64
	// Par2Redundancy is the par2 recovery percentage (PAR2_REDUNDANCY).
	Par2Redundancy int
	// Par2Blocks is par2's block count (PAR2_BLOCKS). Zero means "size the
	// blocks from the image", which is almost always what you want — see
	// [Par2BlockCount].
	Par2Blocks int
	// Par2MemoryMB caps par2's memory use (PAR2_MEMORY_MB). Zero omits -m and
	// leaves par2 its own default, which is half of physical memory.
	Par2MemoryMB int
	// Burner is the optical device to burn to (BURNER).
	Burner string
	// BurnSpeed is the burn speed multiplier (BURN_SPEED).
	BurnSpeed int
	// LabelPrefix begins each disc's ISO 9660 volume label (LABEL_PREFIX).
	LabelPrefix string
	// MaxShrinkAttempts bounds the re-pack loop when an image overshoots its
	// budget (MAX_SHRINK_ATTEMPTS).
	MaxShrinkAttempts int
	// ReserveBytes is the space held back on every disc for README.md,
	// MANIFEST.txt, SHA512SUMS, the index and the brb binary (RESERVE_BYTES).
	ReserveBytes int64
	// ISOMode decides when the burnable ISO images are built (ISO_MODE).
	ISOMode ISOMode
	// KeepISOs keeps a burned disc's ISO in staging instead of deleting it
	// once the bytes are on the medium (KEEP_ISOS).
	KeepISOs bool
	// KeepImages keeps each decrypted image in the staging restore directory
	// instead of deleting it once its contents are extracted (KEEP_IMAGES).
	// The flag --keep-images does the same for one command.
	//
	// This is a READER-side setting in a file both implementations read. It is
	// here because brb.sh has always taken it from the config, so a
	// config that drives one reader has to drive the other, and because the
	// README's own sample prints it — a sample the Go build refused to load
	// while this key was unknown.
	KeepImages bool
	// AssumeYes answers every confirmation without asking, as --yes does for
	// one command (ASSUME_YES). Reader-side, and taken from the config for the
	// same reason as KeepImages: brb.sh has always honoured it.
	//
	// It is a loaded setting to put in a file. `restore` overwrites its
	// destination, and this is what answers the question that would otherwise
	// have stopped it — so a config carrying ASSUME_YES=1 makes every later
	// restore silent about that. It is honoured rather than merely tolerated
	// because a key that means "do not ask" to one reader and nothing at all to
	// the other is the worse of the two failures.
	AssumeYes bool
	// PruneDirs are directories, relative to SourceDir, not to descend into
	// (PRUNE_DIRS). Setting it replaces the defaults.
	PruneDirs []string
	// ExcludeMasks are filename glob patterns to skip (EXCLUDE_MASKS).
	// Setting it replaces the defaults.
	ExcludeMasks []string
	// Jobs is the number of compressor threads (JOBS). 0 means one per CPU.
	Jobs int
	// DistDir holds the copies of brb that are written onto every disc — the
	// bash script, a static binary per architecture and the source tarball, as
	// produced by build-dist.sh (DIST_DIR in the file, BRB_DIST_DIR in the
	// environment). Empty means "look in the usual places"; see ResolveDistDir.
	DistDir string
}

// Dirs are the working subdirectories under Staging.
type Dirs struct {
	// Work holds scratch state: the scan, the index, resume state.
	Work string
	// Img holds plaintext squashfs images, briefly.
	Img string
	// Enc holds encrypted images, their hashes and their par2 data.
	Enc string
	// Discs holds one directory per disc, exactly as it will be burned.
	Discs string
	// ISO holds the finished ISO 9660 images.
	ISO string
	// Restore holds images decrypted during a restore.
	Restore string
}

// ISOMode says when brb materialises the burnable ISO images of a finished
// set. It is a named type rather than a string so that a value that never came
// through ParseISOMode is visible at a glance.
type ISOMode string

// The two ISO modes, spelled as a config file spells them.
const (
	// ISOOnDemand builds each ISO at the moment its disc goes into the drive
	// and drops it again once the disc is written. It is the default: an ISO
	// is a full second copy of its disc directory, so holding twenty of them
	// for the length of a burn campaign keeps staging at roughly 2.2x the
	// compressed set, for days or weeks.
	ISOOnDemand ISOMode = "ondemand"
	// ISOEager builds every ISO at the end of the backup.
	ISOEager ISOMode = "eager"
)

// ISOModes returns the accepted ISO_MODE values, in the order the help text
// and the error message name them.
func ISOModes() []ISOMode { return []ISOMode{ISOOnDemand, ISOEager} }

// ParseISOMode reads an ISO_MODE value. A typo here is not cosmetic: there are
// only two behaviours, "build every ISO now" and "build each one as its disc is
// burned", so an unrecognised value quietly treated as the default would skip
// the ISO build the operator asked for and surface as missing files days into a
// burn campaign.
func ParseISOMode(s string) (ISOMode, error) {
	m := ISOMode(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range ISOModes() {
		if m == known {
			return known, nil
		}
	}
	return "", fmt.Errorf("unknown ISO_MODE %q (expected %s or %s)", s, ISOOnDemand, ISOEager)
}

// String implements fmt.Stringer.
func (m ISOMode) String() string { return string(m) }

// Eager reports whether every ISO is built at the end of the backup.
func (m ISOMode) Eager() bool { return m == ISOEager }

// defaultPrune is the built-in prune list, in the order doctor and `brb help`
// print it: directories that are caches, re-downloadable, or another program's
// copy of bytes that are already somewhere else.
var defaultPrune = []string{
	".cache",
	".local/share/Trash",
	".local/share/Steam",
	".thumbnails",
	".var/app",
	"snap",
	".npm/_cacache",
	".cargo/registry",
	".rustup/toolchains",
	".gradle/caches",
	".m2/repository",
	"go/pkg/mod",
	".local/share/containers",
	".local/share/docker",
	".vagrant.d/boxes",
}

// defaultExclude is the built-in exclude list, in the order doctor and
// `brb help` print it.
// The core-dump pattern is deliberately "core.[0-9]*" rather than a bare
// "core": a mask named "core" would drop every file simply called core, which
// in a Go, Drupal or kernel tree is ordinary source rather than a crash dump.
var defaultExclude = []string{"*.pyc", "*.pyo", "core.[0-9]*", ".DS_Store"}

// DefaultPruneDirs returns a copy of the built-in prune list.
func DefaultPruneDirs() []string { return append([]string(nil), defaultPrune...) }

// DefaultExcludeMasks returns a copy of the built-in exclude list.
func DefaultExcludeMasks() []string { return append([]string(nil), defaultExclude...) }

// Compressions returns the squashfs compressors brb accepts, best default
// first, in the order the help text and the error messages name them.
func Compressions() []string {
	return []string{"zstd", "xz", "gzip", "lz4", "lzo", "none"}
}

// Default returns the built-in configuration. ArchiveName is left empty; Load,
// or ResolveDefaults, derives it from SourceDir and today's date.
//
// The six settings brb.sh also reads — STAGING, AGE_RECIPIENTS_FILE,
// AGE_IDENTITY, BURNER, KEEP_IMAGES and ASSUME_YES — match its defaults
// (reader_defaults near the top of brb.sh, and ASSUME_YES's line after it);
// the rest are writer-only and have no counterpart there, since brb.sh no
// longer writes.
//
// The two home-derived values are left EMPTY when there is no home directory to
// derive them from, rather than joined onto an empty string: filepath.Join
// drops an empty element, so joining an absent home yields the RELATIVE
// ".config/brb/recipients.txt", and brb would read its recipient list — and
// `init-key` would mint the archive's only key — under whatever directory it
// happened to be started in. Load turns the empty values into an error naming
// HOME; see [Config.checkHomeDerived].
func Default() *Config {
	home := homeDir()
	recipients := ""
	if home != "" {
		recipients = filepath.Join(home, ".config", "brb", "recipients.txt")
	}
	return &Config{
		SourceDir:         home,
		ArchiveName:       "",
		Staging:           "/var/tmp/brb",
		AgeRecipientsFile: recipients,
		AgeIdentity:       "",
		DiscType:          disc.BD25,
		DiscCapacityBytes: 0,
		Compression:       "zstd",
		CompressionLevel:  19,
		BlockSize:         "1M",
		PackRatio:         1.00,
		PackRatioAdapt:    true,
		PackRatioWindow:   3,
		PackRatioMargin:   1.05,
		Par2Redundancy:    10,
		Par2Blocks:        0, // auto: ~1 MiB blocks, see Par2BlockCount
		Par2MemoryMB:      0, // omit -m; par2's own default is half of RAM
		Burner:            "/dev/sr0",
		BurnSpeed:         4,
		LabelPrefix:       "BACKUP",
		MaxShrinkAttempts: 4,
		ReserveBytes:      104857600,
		ISOMode:           ISOOnDemand,
		KeepISOs:          false,
		PruneDirs:         DefaultPruneDirs(),
		ExcludeMasks:      DefaultExcludeMasks(),
		Jobs:              0,
	}
}

// DefaultConfigPath returns $BRB_CONFIG if set, else $HOME/.config/brb/config,
// matching brb.sh's CONFIG_FILE.
//
// It returns "" when neither is available, for the reason [Default] gives: a
// join onto an absent home is a relative path, and brb would read its
// configuration out of the current directory. brb.sh refuses the same
// situation — under set -u the CONFIG_FILE="${BRB_CONFIG:-$HOME/.config/brb/
// config}" among its defaults aborts with "HOME: unbound variable" — and Load
// turns the empty result into an error saying the same thing in words.
func DefaultConfigPath() string {
	if p := os.Getenv("BRB_CONFIG"); p != "" {
		return p
	}
	home := homeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "brb", "config")
}

// Dirs returns the working subdirectories of Staging.
func (c *Config) Dirs() Dirs {
	return Dirs{
		Work:    filepath.Join(c.Staging, "work"),
		Img:     filepath.Join(c.Staging, "img"),
		Enc:     filepath.Join(c.Staging, "enc"),
		Discs:   filepath.Join(c.Staging, "discs"),
		ISO:     filepath.Join(c.Staging, "iso"),
		Restore: filepath.Join(c.Staging, "restore"),
	}
}

// Capacity returns the raw media capacity in bytes: DiscCapacityBytes when it
// is set, otherwise the capacity of DiscType.
func (c *Config) Capacity() int64 {
	if c.DiscCapacityBytes > 0 {
		return c.DiscCapacityBytes
	}
	return c.DiscType.Capacity()
}

// Budget apportions one disc between ISO overhead, the reserved plaintext
// files, par2 recovery data and the squashfs image.
func (c *Config) Budget() (disc.Budget, error) {
	b, err := disc.Compute(c.Capacity(), c.ReserveBytes, c.Par2Redundancy)
	if err != nil {
		return b, fmt.Errorf("disc budget for %s: %w", c.DiscType, err)
	}
	return b, nil
}

// ArchiveNameFor derives the default archive name for a source directory and a
// date: the directory's base name, a hyphen, and YYYY-MM-DD.
func ArchiveNameFor(sourceDir string, t time.Time) string {
	base := filepath.Base(strings.TrimRight(sourceDir, string(filepath.Separator)))
	switch base {
	case "", ".", "..", string(filepath.Separator):
		base = "backup"
	}
	return base + "-" + t.Format("2006-01-02")
}

// ResolveDefaults fills in values that can only be derived once every layer has
// been applied. It is idempotent, and Load calls it for you.
func (c *Config) ResolveDefaults() {
	if c.ArchiveName == "" {
		c.ArchiveName = ArchiveNameFor(c.SourceDir, time.Now())
	}
}

// Load starts from Default, applies the configuration file when it exists, then
// the environment, which wins. A missing file is not an error; an unreadable,
// malformed or non-regular one is. Pass "" for path to use DefaultConfigPath.
//
// Each adjust function runs once every layer has been applied and before the
// checks that judge the result: that is where a command-line flag that stands
// for a setting has to be applied. `backup --public-archive` is one: it means
// PUBLIC_ARCHIVE=1, but it used to be applied by the CLI after Load returned,
// so it could not reach checkHomeDerived's public-archive exemption. With no
// HOME and no AGE_RECIPIENTS_FILE, PUBLIC_ARCHIVE=1 got through and the flag
// that the README calls the same thing was refused — told to name a recipients
// file a public archive never reads.
func Load(path string, adjust ...func(*Config)) (*Config, error) {
	c := Default()
	if path == "" {
		path = DefaultConfigPath()
		if path == "" {
			return nil, errors.New("cannot locate the configuration file: HOME is not set, " +
				"so there is no $HOME/.config/brb/config to fall back to — set HOME, or name " +
				"the file with -c or BRB_CONFIG")
		}
	}
	fi, err := os.Stat(path)
	switch {
	case err == nil && fi.IsDir():
		return nil, fmt.Errorf("config file %s is a directory", path)
	case err == nil && !fi.Mode().IsRegular():
		// A FIFO, a device, a socket, or a pipe handed over as /dev/fd/N by
		// `-c <(...)`. brb.sh's load_config tests -f, and refuses every one of
		// these in the same words; this used to read them. os.ReadFile on a
		// FIFO blocks until a writer appears, so `brb -c fifo` — and `brb help`,
		// which loads the same way — hung past the first Ctrl-C, and with
		// BRB_CONFIG=<(printf 'STAGING=...') the two readers ran against two
		// different staging directories, brb.sh having said "no config file"
		// and fallen back to its defaults. os.Stat follows a symlink and never
		// opens the file, so it cannot block, and a symlink to a regular config
		// still loads in both readers.
		//
		// The stat and ParseFile's open are still two lookups of one name. Only
		// someone who can replace the file in its directory can get between
		// them, and that someone already controls the configuration outright.
		return nil, fmt.Errorf("config file %s is not a regular file", path)
	case err == nil:
		vals, err := ParseFile(path)
		if err != nil {
			return nil, err
		}
		if err := c.Apply(vals); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		// No configuration file: defaults and environment only.
	default:
		return nil, fmt.Errorf("config file %s: %w", path, err)
	}
	if err := c.ApplyEnv(os.Getenv); err != nil {
		return nil, err
	}
	for _, f := range adjust {
		f(c)
	}
	c.ResolveDefaults()
	if err := c.checkHomeDerived(); err != nil {
		return nil, err
	}
	return c, nil
}

// checkHomeDerived refuses a configuration that would only have loaded because
// a home-derived default quietly went missing.
//
// Every default path brb has is either absolute (/var/tmp/brb) or derived from
// $HOME. With no home — a systemd unit with no User=, `env -i`, a bare
// container — the derived ones are empty, and carrying on would mean encrypting
// every disc to whatever recipients file turned up relative to the current
// directory. /tmp and /var/tmp are 1777, so that file need not even be the
// operator's: a set encrypted to somebody else's key is not recoverable, and
// nothing later in the run would say so. Refuse here, once, naming the
// variable, exactly as brb.sh refuses at its first ${VAR:-$HOME/...} under
// set -u. Nothing is checked when HOME is set: a deliberately relative path in
// a config file is the operator's business.
func (c *Config) checkHomeDerived() error {
	if homeDir() != "" {
		return nil
	}
	// A public archive mints its own keypair and never reads this file, the
	// same exemption Validate makes.
	if c.AgeRecipientsFile == "" && !c.PublicArchive {
		return errors.New("AGE_RECIPIENTS_FILE has no value and no default: HOME is not set, " +
			"so brb cannot fall back to $HOME/.config/brb/recipients.txt — set HOME, or give " +
			"AGE_RECIPIENTS_FILE (and AGE_IDENTITY, to restore) absolute paths")
	}
	return nil
}

// Keys returns every configuration key recognised in the file and the
// environment, sorted, so that `doctor` and the tests can enumerate them.
func Keys() []string {
	return []string{
		"AGE_IDENTITY",
		"AGE_RECIPIENTS_FILE",
		"ARCHIVE_NAME",
		"ASSUME_YES",
		"BLOCK_SIZE",
		"BURNER",
		"BURN_SPEED",
		"COMPRESSION",
		"COMPRESSION_LEVEL",
		"DISC_CAPACITY_BYTES",
		"DISC_TYPE",
		"DIST_DIR",
		"EXCLUDE_MASKS",
		"ISO_MODE",
		"JOBS",
		"KEEP_IMAGES",
		"KEEP_ISOS",
		"LABEL_PREFIX",
		"MAX_SHRINK_ATTEMPTS",
		"PACK_RATIO",
		"PACK_RATIO_ADAPT",
		"PACK_RATIO_MARGIN",
		"PACK_RATIO_WINDOW",
		"PAR2_BLOCKS",
		"PAR2_MEMORY_MB",
		"PAR2_REDUNDANCY",
		"PRUNE_DIRS",
		"PUBLIC_ARCHIVE",
		"RESERVE_BYTES",
		"SOURCE_DIR",
		"STAGING",
	}
}

// isArrayKey reports whether a key holds a list rather than a scalar.
func isArrayKey(key string) bool {
	return key == "PRUNE_DIRS" || key == "EXCLUDE_MASKS"
}

// isKnownKey reports whether key is one Keys lists.
func isKnownKey(key string) bool {
	for _, k := range Keys() {
		if k == key {
			return true
		}
	}
	return false
}

// EnvName returns the environment variable that carries a configuration key.
//
// It is the key itself for everything but DIST_DIR, which is read from
// BRB_DIST_DIR: the bare name is generic enough that an exported DIST_DIR would
// as likely belong to something else on the machine, and picking it up would
// send brb's disc payload somewhere the operator never meant. The file key
// stays DIST_DIR, so one config file still reads the same to both
// implementations — brb.sh does not carry the payload and ignores the key.
func EnvName(key string) string {
	if key == "DIST_DIR" {
		return "BRB_DIST_DIR"
	}
	return key
}

// Apply merges parsed configuration values into c. Keys are applied in sorted
// order so that a file with several problems always reports the same one first.
// An unrecognised key is an error naming it and its line.
func (c *Config) Apply(vals map[string]Value) error {
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := c.set(k, vals[k]); err != nil {
			return err
		}
	}
	return nil
}

// ApplyEnv applies the same key names from the process environment, which takes
// precedence over the configuration file. An empty or unset variable is
// ignored, exactly as brb.sh's ${VAR:-default} treats it. Pass os.Getenv, or a
// stub in tests; nil means os.Getenv.
//
// The shell has already stripped quoting from an environment variable, so only
// two conveniences are applied, and each to its own kind of value.
//
// A scalar has a lone ~ or a leading ~/, and $HOME or ${HOME} anywhere in it,
// expanded when HOME is set (expandHomePath; ~user and a ~ further in are left
// alone), and is used exactly as written when HOME is not. That is the rule
// brb.sh applies, HOME unset included, to the environment values it reads
// (env_home_expand), so STAGING='~/brb' from a systemd unit names one
// directory to both readers; a refusal of the no-HOME case here would be one
// only this reader made. The same marker in the FILE with no HOME is refused
// (homeOrErr), where it has a line to point at.
//
// A PRUNE_DIRS or EXCLUDE_MASKS value written as an array literal, "( a b )",
// is parsed the way the file would parse it: expanded, and refused when HOME is
// not set. Any other value of those two is one element taken verbatim, with no
// expansion at all, since a shell cannot export an array and a bare word in the
// environment is one entry, never a list split on spaces: a directory called
// "Old Stuff" would otherwise become two prune entries that match nothing. This
// comment used to promise the expansion for those too. It was never applied,
// and would not help if it were: prune entries are relative to SOURCE_DIR and
// lose their leading '/', and a mask is matched against a base name.
func (c *Config) ApplyEnv(getenv func(string) string) error {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, k := range Keys() {
		name := EnvName(k)
		raw := getenv(name)
		if raw == "" {
			continue
		}
		v, err := envValue(k, raw)
		if err != nil {
			return fmt.Errorf("environment variable %s: %w", name, err)
		}
		if err := c.set(k, v); err != nil {
			return fmt.Errorf("environment variable %s: %w", name, err)
		}
	}
	return nil
}

// envValue turns one environment string into a Value.
//
// An array literal may have blanks in front of it, as the prefix test allows,
// and they are dropped before it is handed to Parse. Kept, they sat between
// the '=' and the '(' of the line built here, and PRUNE_DIRS=' ( a )' was
// refused as a syntax error in a line nobody wrote.
func envValue(key, raw string) (Value, error) {
	if lit := strings.TrimLeft(raw, " \t"); isArrayKey(key) && strings.HasPrefix(lit, "(") {
		vals, err := Parse(key+"="+lit, "environment")
		if err != nil {
			return Value{}, err
		}
		v, ok := vals[key]
		if !ok || !v.IsArray {
			return Value{}, fmt.Errorf("%w: malformed array literal %q", ErrSyntax, raw)
		}
		v.Line = 0
		return v, nil
	}
	if isArrayKey(key) {
		return Value{Array: []string{raw}, IsArray: true}, nil
	}
	return Value{Scalar: expandHomePath(raw)}, nil
}

// set applies one key.
//
// An empty scalar — KEY= or KEY="" — leaves the setting exactly as it was,
// for every key. That is what the sample config in `brb help` and the README
// relies on: DISC_CAPACITY_BYTES= and DIST_DIR= are how they say "not
// overridden", and it is what the same file means to brb.sh, whose
// ${VAR:-default} treats an empty variable as an unset one. Before this rule
// a pasted sample failed to load with "DISC_CAPACITY_BYTES: invalid integer".
// The two array keys are the deliberate exception: PRUNE_DIRS=() and even
// PRUNE_DIRS="" mean "prune nothing", because for them the defaults are a
// list an operator may want to switch off, and a value that could not do so
// would leave no spelling for it; see [Value.list]. An unknown key is still an
// error even when it is empty: NO_SUCH_KEY= in a shared file is the same typo
// as NO_SUCH_KEY=1, and the README promises it is reported.
//
// The parity claim above was only half true until brb.sh's load_config began
// applying its defaults a second time, after sourcing the file
// (reader_defaults). Applied only before, as they were, an empty STAGING=,
// AGE_RECIPIENTS_FILE= or BURNER= in the file overwrote the default with
// nothing there, while it left the default in force here.
//
// KEEP_IMAGES used to be this comment's example, which was the wrong example:
// it is a real key brb.sh has always read, printed in the README's own sample
// config, and refusing it meant the Go build would not load a file the sample
// told an operator to write. Reader-side keys are keys.
func (c *Config) set(key string, v Value) error {
	if !v.IsArray && v.Scalar == "" && !isArrayKey(key) && isKnownKey(key) {
		return nil
	}
	switch key {
	case "SOURCE_DIR":
		return v.str(key, &c.SourceDir)
	case "ARCHIVE_NAME":
		return v.str(key, &c.ArchiveName)
	case "STAGING":
		return v.str(key, &c.Staging)
	case "AGE_RECIPIENTS_FILE":
		return v.str(key, &c.AgeRecipientsFile)
	case "AGE_IDENTITY":
		return v.str(key, &c.AgeIdentity)
	case "DISC_TYPE":
		s, err := v.scalar(key)
		if err != nil {
			return err
		}
		t, err := disc.ParseType(s)
		if err != nil {
			return fmt.Errorf("%sDISC_TYPE: %w", v.where(), err)
		}
		c.DiscType = t
		return nil
	case "DISC_CAPACITY_BYTES":
		return v.i64(key, &c.DiscCapacityBytes)
	case "COMPRESSION":
		s, err := v.scalar(key)
		if err != nil {
			return err
		}
		c.Compression = strings.ToLower(strings.TrimSpace(s))
		return nil
	case "COMPRESSION_LEVEL":
		return v.int(key, &c.CompressionLevel)
	case "BLOCK_SIZE":
		// Trimmed here, like COMPRESSION above, because validateBlockSize trims
		// before parsing and the value itself is handed to mksquashfs -b as
		// written. BLOCK_SIZE="1M " therefore validated clean and then aborted
		// the run at the first image with mksquashfs's own "invalid block size",
		// after preflight and a full walk of the source tree. Validating one
		// string and using another is the whole of that bug.
		s, err := v.scalar(key)
		if err != nil {
			return err
		}
		c.BlockSize = strings.TrimSpace(s)
		return nil
	case "PACK_RATIO":
		return v.f64(key, &c.PackRatio)
	case "PACK_RATIO_ADAPT":
		return v.boolInt(key, &c.PackRatioAdapt)
	case "PUBLIC_ARCHIVE":
		return v.boolInt(key, &c.PublicArchive)
	case "PACK_RATIO_WINDOW":
		return v.int(key, &c.PackRatioWindow)
	case "PACK_RATIO_MARGIN":
		return v.f64(key, &c.PackRatioMargin)
	case "PAR2_REDUNDANCY":
		return v.int(key, &c.Par2Redundancy)
	case "PAR2_BLOCKS":
		return v.int(key, &c.Par2Blocks)
	case "PAR2_MEMORY_MB":
		return v.int(key, &c.Par2MemoryMB)
	case "BURNER":
		return v.str(key, &c.Burner)
	case "BURN_SPEED":
		return v.int(key, &c.BurnSpeed)
	case "LABEL_PREFIX":
		return v.str(key, &c.LabelPrefix)
	case "MAX_SHRINK_ATTEMPTS":
		return v.int(key, &c.MaxShrinkAttempts)
	case "RESERVE_BYTES":
		return v.i64(key, &c.ReserveBytes)
	case "ISO_MODE":
		s, err := v.scalar(key)
		if err != nil {
			return err
		}
		m, err := ParseISOMode(s)
		if err != nil {
			// Rejected as the file is read rather than in Validate: a mode that
			// only failed later would first let a whole backup run, and the
			// commands that never call Validate would never notice at all.
			return fmt.Errorf("%s%w", v.where(), err)
		}
		c.ISOMode = m
		return nil
	case "KEEP_ISOS":
		return v.boolInt(key, &c.KeepISOs)
	case "KEEP_IMAGES":
		return v.boolInt(key, &c.KeepImages)
	case "ASSUME_YES":
		return v.boolInt(key, &c.AssumeYes)
	case "JOBS":
		return v.int(key, &c.Jobs)
	case "DIST_DIR":
		return v.str(key, &c.DistDir)
	case "PRUNE_DIRS":
		c.PruneDirs = v.list()
		return nil
	case "EXCLUDE_MASKS":
		c.ExcludeMasks = v.list()
		return nil
	default:
		return fmt.Errorf("%sunknown configuration key %q", v.where(), key)
	}
}

// where renders "line N: " for a value that came from a file, and "" for one
// that came from the environment.
func (v Value) where() string {
	if v.Line > 0 {
		return fmt.Sprintf("line %d: ", v.Line)
	}
	return ""
}

// scalar returns the value of a setting that must not be an array.
func (v Value) scalar(key string) (string, error) {
	if v.IsArray {
		return "", fmt.Errorf("%s%s does not take an array value", v.where(), key)
	}
	return v.Scalar, nil
}

// list returns the elements of an array setting. A scalar becomes a
// single-element list, or an empty one when it is blank: PRUNE_DIRS="" is the
// one spelling left for "prune nothing" once an empty scalar means "leave the
// default" everywhere else, and an empty element inside an array is dropped
// rather than becoming a mask that matches everything.
func (v Value) list() []string {
	if v.IsArray {
		out := make([]string, 0, len(v.Array))
		for _, s := range v.Array {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if strings.TrimSpace(v.Scalar) == "" {
		return []string{}
	}
	return []string{v.Scalar}
}

func (v Value) str(key string, dst *string) error {
	s, err := v.scalar(key)
	if err != nil {
		return err
	}
	*dst = s
	return nil
}

func (v Value) int(key string, dst *int) error {
	s, err := v.scalar(key)
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("%s%s: invalid integer %q", v.where(), key, s)
	}
	*dst = n
	return nil
}

// boolInt applies a setting written as 0 or 1.
//
// The accepted spellings are exactly brb.sh's bool_setting: 1/true/yes/on and
// 0/false/no/off, in any case, and nothing else. One config file drives both
// implementations, and the README promises that a boolean written for one
// reader is not misread by the other, and that "a spelling neither of them can
// read as a boolean stops the Go build at load".
//
// It did not. Two clauses used to widen this grammar past bash's and break both
// halves of that promise. An Atoi fallback took any integer as a number, so
// KEEP_IMAGES=2 loaded here as TRUE while bool_setting killed brb.sh outright;
// its stated reason, "because shell arithmetic would too", was wrong about the
// shell, which matches the eight words with a case statement and dies before
// any arithmetic sees the value. And TrimSpace ran before the match, so a
// quoted " 1" was accepted here and refused there. On ASSUME_YES the loose side
// was the dangerous one: a stray 2 turned off the confirmation that stands in
// front of a restore overwriting its destination.
//
// Anything outside the grammar is an error rather than a silent false: a typo
// read as "off" would quietly turn off the thing the operator asked for.
func (v Value) boolInt(key string, dst *bool) error {
	s, err := v.scalar(key)
	if err != nil {
		return err
	}
	switch strings.ToLower(s) {
	case "1", "true", "yes", "on":
		*dst = true
		return nil
	case "0", "false", "no", "off":
		*dst = false
		return nil
	}
	return fmt.Errorf("%s%s: expected 0 or 1 (also true/false, yes/no, on/off), got %q",
		v.where(), key, s)
}

// f64 applies a setting written as a decimal number.
func (v Value) f64(key string, dst *float64) error {
	s, err := v.scalar(key)
	if err != nil {
		return err
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return fmt.Errorf("%s%s: invalid number %q", v.where(), key, s)
	}
	*dst = f
	return nil
}

func (v Value) i64(key string, dst *int64) error {
	s, err := v.scalar(key)
	if err != nil {
		return err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return fmt.Errorf("%s%s: invalid integer %q", v.where(), key, s)
	}
	*dst = n
	return nil
}

// Validate reports everything wrong with the configuration at once, so a
// mistake is not discovered one run at a time. The returned error is a join of
// the individual problems.
func (c *Config) Validate() error {
	var errs []error

	if c.SourceDir == "" {
		errs = append(errs, errors.New("SOURCE_DIR is empty"))
	} else if fi, err := os.Stat(c.SourceDir); err != nil {
		errs = append(errs, fmt.Errorf("SOURCE_DIR: source directory does not exist: %s: %w", c.SourceDir, err))
	} else if !fi.IsDir() {
		errs = append(errs, fmt.Errorf("SOURCE_DIR: not a directory: %s", c.SourceDir))
	}

	if c.Staging == "" {
		errs = append(errs, errors.New("STAGING is empty"))
	}
	// A public archive mints its own keypair and never reads this file, so an
	// empty setting is only a problem for the ordinary case.
	if c.AgeRecipientsFile == "" && !c.PublicArchive {
		errs = append(errs, errors.New("AGE_RECIPIENTS_FILE is empty"))
	}
	if c.LabelPrefix == "" {
		errs = append(errs, errors.New("LABEL_PREFIX is empty"))
	}
	// ARCHIVE_NAME is copied verbatim into MANIFEST.txt and every disc's
	// README.md — documents whose whole purpose is to be read by a stranger in
	// fifteen years — and it identifies the set in state.json. A newline pasted
	// in from a terminal splits the README's title line and injects a second
	// heading; an ESC byte is invisible in the config and repaints the reader's
	// terminal. LABEL_PREFIX survives the same treatment only because
	// tools.SanitiseLabel scrubs it on the way to xorriso; nothing scrubs this.
	// Refuse it before the run, not after every disc carries it.
	if err := checkArchiveName(c.ArchiveName); err != nil {
		errs = append(errs, err)
	}

	if _, err := disc.ParseType(string(c.DiscType)); err != nil {
		errs = append(errs, fmt.Errorf("DISC_TYPE: %w", err))
	}
	// Load rejects a bad ISO_MODE outright; this catches a Config assembled in
	// code, where the zero value of the field is an empty string.
	if _, err := ParseISOMode(string(c.ISOMode)); err != nil {
		errs = append(errs, err)
	}
	if c.DiscCapacityBytes < 0 {
		errs = append(errs, fmt.Errorf("DISC_CAPACITY_BYTES must not be negative, got %d", c.DiscCapacityBytes))
	}
	if c.ReserveBytes < 0 {
		errs = append(errs, fmt.Errorf("RESERVE_BYTES must not be negative, got %d", c.ReserveBytes))
	}

	if !(c.PackRatio > 0) || math.IsInf(c.PackRatio, 0) || math.IsNaN(c.PackRatio) {
		errs = append(errs, fmt.Errorf("PACK_RATIO must be a positive number, got %g", c.PackRatio))
	}
	// A window of zero is the shape of the bug this feature exists to avoid: an
	// empty window has no worst case, so an estimate taken from it is not a
	// measurement at all. Refuse it by name rather than silently disable the
	// adaptation the operator asked for.
	//
	// With adaptation off the window is never read, but it is still checked:
	// accepting it there would relax what loads today, and PACK_RATIO_MARGIN,
	// equally unused then, would want the same treatment. What changes with
	// the mode is the advice. It used to be "set PACK_RATIO_ADAPT=0" in both,
	// so an operator who followed it and kept the zero got the same refusal
	// back, word for word, telling them to set what they had just set.
	if c.PackRatioWindow < 1 {
		hint := "set PACK_RATIO_ADAPT=0, not a window below 1, to stop learning the ratio from finished discs"
		if !c.PackRatioAdapt {
			hint = "unused while PACK_RATIO_ADAPT=0, but still checked; remove the line to take the default"
		}
		errs = append(errs, fmt.Errorf("PACK_RATIO_WINDOW must be at least 1, got %d (%s)",
			c.PackRatioWindow, hint))
	}
	// Below 1.0 the margin plans every disc to come out over budget, and each
	// overshoot costs a full mksquashfs pass over multiple gigabytes.
	// The upper bound matters as much as the lower one. round3 multiplies by
	// 1000 before rounding, so a margin past about 1.8e305 makes the learned
	// ratio +Inf; that reaches State.PackRatio, encoding/json refuses to marshal
	// it, and SaveState returns an error AFTER disc 1 is built, encrypted and
	// protected — the run dies with "json: unsupported value: +Inf" and leaves
	// no state to resume from. Ten is far past any safety factor with a use.
	// The range test also subsumes the IsInf call it replaces.
	//
	// The message names both ends. It named only the lower one after the upper
	// was added, so PACK_RATIO_MARGIN=11 was refused for "must be at least
	// 1.0" — a rule it keeps — and never told what it broke.
	if !(c.PackRatioMargin >= 1 && c.PackRatioMargin <= packRatioMarginMax) {
		errs = append(errs, fmt.Errorf("PACK_RATIO_MARGIN is a safety factor over the measured "+
			"ratio and must be between 1.0 and %d, got %g", packRatioMarginMax, c.PackRatioMargin))
	}

	if err := c.validateCompression(); err != nil {
		errs = append(errs, err)
	}
	if err := validateBlockSize(c.BlockSize); err != nil {
		errs = append(errs, err)
	}

	if c.Par2Redundancy < 1 || c.Par2Redundancy > 100 {
		errs = append(errs, fmt.Errorf("PAR2_REDUNDANCY must be between 1 and 100, got %d", c.Par2Redundancy))
	}
	if c.Par2Blocks < 0 {
		errs = append(errs, fmt.Errorf("PAR2_BLOCKS must not be negative, got %d", c.Par2Blocks))
	}
	if c.Par2Blocks > par2MaxBlocks {
		errs = append(errs, fmt.Errorf("PAR2_BLOCKS must be at most %d, got %d (par2 rejects more)",
			par2MaxBlocks, c.Par2Blocks))
	}
	if c.Par2MemoryMB < 0 {
		errs = append(errs, fmt.Errorf("PAR2_MEMORY_MB must not be negative, got %d", c.Par2MemoryMB))
	}
	if c.BurnSpeed < 0 {
		errs = append(errs, fmt.Errorf("BURN_SPEED must not be negative, got %d", c.BurnSpeed))
	}
	if c.MaxShrinkAttempts < 0 {
		errs = append(errs, fmt.Errorf("MAX_SHRINK_ATTEMPTS must not be negative, got %d", c.MaxShrinkAttempts))
	}
	if c.Jobs > jobsMax {
		errs = append(errs, fmt.Errorf("JOBS must be at most %d, got %d (mksquashfs sizes its "+
			"reader and block buffers from -processors and aborts when they will not fit)",
			jobsMax, c.Jobs))
	}
	if c.Jobs < 0 {
		errs = append(errs, fmt.Errorf("JOBS must not be negative, got %d", c.Jobs))
	}

	// Only worth computing once the inputs it depends on are sane.
	if len(errs) == 0 {
		if _, err := c.Budget(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// compressionLevelRange gives the level range a compressor accepts, and
// whether the level is used at all: mksquashfs takes -Xcompression-level for
// zstd, gzip and lzo, and xz, lz4 and none ignore it.
func compressionLevelRange(comp string) (lo, hi int, used bool) {
	switch comp {
	case "zstd":
		return 1, 22, true
	case "gzip":
		return 1, 9, true
	case "lzo":
		return 1, 9, true
	}
	return 0, 0, false
}

// packRatioMarginMax bounds PACK_RATIO_MARGIN from above. It is a safety factor
// multiplied into a measured ratio, so anything past a few is meaningless; ten
// is generous. The bound exists because round3 multiplies by 1000 before
// rounding, so a margin past about 1.8e305 makes the learned ratio +Inf, which
// State.PackRatio then cannot be marshalled to JSON — a run that dies saving
// state after a disc is already built and leaves nothing to resume from.
const packRatioMarginMax = 10

// jobsMax is a sanity ceiling on JOBS, not a hardware limit. mksquashfs sizes
// its reader and block buffers from -processors and aborts when they will not
// fit, so an absurd value fails at the first image, after preflight and a full
// walk of the source tree. Refusing it at load costs nothing and turns a
// mksquashfs error into a message naming the setting.
const jobsMax = 1024

// maxArchiveName is the longest ARCHIVE_NAME that can reach an ISO.
//
// The name is handed to xorriso as the publisher string (-p, see
// tools.ISOOptions.Publish), and ISO 9660 holds that field in 128 bytes.
// xorriso refuses a longer one outright — "Name too long with option
// -preparer_id (130 > 128)" — rather than truncating, and it counts bytes, so
// 65 two-byte characters is already too many.
const maxArchiveName = 128

// checkArchiveName rejects an ARCHIVE_NAME that cannot be written into a
// document and read back as itself: any C0 control byte (newline, tab, CR,
// ESC), DEL, C1 controls in either spelling (UTF-8 U+0080..U+009F or raw
// 0x80..0x9F bytes outside valid UTF-8, matching ui.Visible), and '/' — the
// last is not used as a path component today, but a name that could not become
// one is cheap insurance.
//
// Length is checked for a different reason, and it is checked here because
// this is the only moment it costs nothing. ISO_MODE is "ondemand" by default,
// so nothing builds an ISO during a backup: a name too long for the publisher
// field let the whole set be packed, encrypted, protected and reported
// finished, and then failed every `burn` and `iso` afterwards, with the run
// that could have been stopped in its first second already hours gone.
func checkArchiveName(name string) error {
	for i := 0; i < len(name); {
		c := name[i]
		if c < 0x80 {
			if c < 0x20 || c == 0x7f || c == '/' {
				return fmt.Errorf("ARCHIVE_NAME must not contain %q: it is copied verbatim "+
					"into MANIFEST.txt and README.md on every disc", rune(c))
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(name[i:])
		if r >= 0x80 && r <= 0x9f {
			return fmt.Errorf("ARCHIVE_NAME must not contain %q: it is copied verbatim "+
				"into MANIFEST.txt and README.md on every disc", r)
		}
		if r == utf8.RuneError && size == 1 && c <= 0x9f {
			return fmt.Errorf("ARCHIVE_NAME must not contain byte 0x%02x: it is copied verbatim "+
				"into MANIFEST.txt and README.md on every disc", c)
		}
		i += size
	}
	if n := len(name); n > maxArchiveName {
		return fmt.Errorf("ARCHIVE_NAME is %d bytes; it becomes the ISO's publisher field, which "+
			"holds %d, so every disc's ISO would fail to build long after the set was written — "+
			"shorten it (unset, it is derived from the last element of SOURCE_DIR)", n, maxArchiveName)
	}
	return nil
}

func (c *Config) validateCompression() error {
	known := false
	for _, n := range Compressions() {
		if n == c.Compression {
			known = true
			break
		}
	}
	if !known {
		return fmt.Errorf("COMPRESSION %q is not one of %s",
			c.Compression, strings.Join(Compressions(), ", "))
	}
	lo, hi, used := compressionLevelRange(c.Compression)
	if used && (c.CompressionLevel < lo || c.CompressionLevel > hi) {
		return fmt.Errorf("COMPRESSION_LEVEL %d is out of range for %s (%d-%d)",
			c.CompressionLevel, c.Compression, lo, hi)
	}
	if !used && c.CompressionLevel < 0 {
		return fmt.Errorf("COMPRESSION_LEVEL must not be negative, got %d", c.CompressionLevel)
	}
	return nil
}

// BlockSizeBytes converts BLOCK_SIZE ("4K", "1M", "131072") to bytes.
func BlockSizeBytes(s string) (int64, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, errors.New("BLOCK_SIZE is empty")
	}
	mult := int64(1)
	switch t[len(t)-1] {
	case 'K', 'k':
		mult, t = 1024, t[:len(t)-1]
	case 'M', 'm':
		mult, t = 1024*1024, t[:len(t)-1]
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("BLOCK_SIZE %q is not a size like 4K, 128K or 1M", s)
	}
	// The suffix multiply has to be checked, not just the digits. Go's int64
	// multiplication wraps silently, so "18014398509481988K" — (4+2^54)*1024,
	// which is 4096 + 2^64 — came back as exactly 4096 and sailed through
	// validateBlockSize's power-of-two range below. A number that means nothing
	// was accepted as the default block size, and the check that exists to
	// catch a bad BLOCK_SIZE before the run said the value was fine.
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("BLOCK_SIZE %q is not a size like 4K, 128K or 1M", s)
	}
	return n * mult, nil
}

// validateBlockSize enforces what mksquashfs enforces: a power of two between
// 4 KiB and 1 MiB. Catching it here saves discovering it hours into a run.
func validateBlockSize(s string) error {
	n, err := BlockSizeBytes(s)
	if err != nil {
		return err
	}
	if n < 4096 || n > 1024*1024 || n&(n-1) != 0 {
		return fmt.Errorf("BLOCK_SIZE %q must be a power of two between 4K and 1M", s)
	}
	return nil
}
