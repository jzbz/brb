# Homebrew

A Linux formula in the shared tap (`github.com/jzbz/homebrew-tap`).

## The tap

`github.com/jzbz/homebrew-tap` holds the project formulas alongside the macOS
casks, as `Formula/brb.rb`:

    brew tap jzbz/tap
    brew install brb

or in one step, without tapping first:

    brew install jzbz/tap/brb

The formula installs the published static Linux Go binary (`brb`), the
read-only restore script (`brb.sh`), and their core runtime dependencies
(`age`, `par2`, `squashfs`, `xorriso`). Optional host tools (`ddrescue` /
`gddrescue`, `udisks2`, `eject`) remain best installed from the distribution's
package manager.

## Two copies of the formula

`brb.rb` here is the template, with `__VERSION__`, `__SHA256_AARCH64__`,
`__SHA256_AMD64__` and `__SHA256_SH__` placeholders. The tap's
`Formula/brb.rb` is that template with a published release's version and
verified hashes filled in. Edit the template, never the tap's copy: the next
release overwrites the tap's copy from the template.

## Per release

Only after the release is published and `SHA256SUMS.asc` is attached. From this
repository's root, with the tap checked out beside it:

    ./packaging/homebrew/update-formula.sh v0.5.0 ../homebrew-tap/Formula/brb.rb

The script writes into a temporary file beside the target and moves it into
place only once every check has passed; a failure leaves the tap's copy
untouched.

It writes the file and stops. Stage the one file, check the diff, and sign the
commit by hand:

    git -C ../homebrew-tap add Formula/brb.rb
    git -C ../homebrew-tap diff --staged

    cd ../homebrew-tap && git commit -S -F - <<'EOF'
    brb 0.5.0
    EOF

Verify the signed commit before pushing:

    git -C ../homebrew-tap fetch origin
    git -C ../homebrew-tap log --format='%h %G? %GF %s' HEAD --not --remotes
    git -C ../homebrew-tap push origin master

## What the script checks

It downloads `SHA256SUMS` and `SHA256SUMS.asc` first and verifies the signature
from gpg's machine-readable status lines: exactly one signature, `GOODSIG`, no
bad/expired/revoked/unverifiable result, and `VALIDSIG` naming the release
key's full fingerprint. Only then does it download both Linux binaries and
`brb.sh`, hash each one, and require every asset to match its single line in
the signed `SHA256SUMS`.

That check is the only point where the release key touches the tap, because the
formula carries no signature of its own: a Homebrew user trusts the tap's git
history unless verifying `SHA256SUMS.asc` by hand.

## The release key

The script needs gpg with the release key's public half already in its keyring;
it imports nothing and fetches no key. On another machine, import it once from
a keyserver:

    gpg --locate-keys jz@jz.bz

or from GitHub:

    curl -sL https://github.com/jzbz.gpg | gpg --import

and check that `gpg --fingerprint 252B901C88853CF9F9392559249738C8641C3359`
shows `252B 901C 8885 3CF9 F939  2559 2497 38C8 641C 3359`.
