class Brb < Formula
  desc "Independent, mountable, encrypted Blu-ray backup discs"
  homepage "https://github.com/jzbz/brb"
  version "__VERSION__"
  license "MIT"

  livecheck do
    url :stable
    strategy :github_latest
  end

  depends_on "age"
  depends_on :linux
  depends_on "par2"
  depends_on "squashfs"
  depends_on "xorriso"

  on_arm do
    url "https://github.com/jzbz/brb/releases/download/v__VERSION__/brb-v__VERSION__-linux-aarch64", using: :nounzip
    sha256 "__SHA256_AARCH64__"
  end

  on_intel do
    url "https://github.com/jzbz/brb/releases/download/v__VERSION__/brb-v__VERSION__-linux-amd64", using: :nounzip
    sha256 "__SHA256_AMD64__"
  end

  resource "brb.sh" do
    url "https://github.com/jzbz/brb/releases/download/v__VERSION__/brb-v__VERSION__.sh", using: :nounzip
    sha256 "__SHA256_SH__"
  end

  def install
    arch = Hardware::CPU.arm? ? "aarch64" : "amd64"
    bin.install "brb-v#{version}-linux-#{arch}" => "brb"
    resource("brb.sh").stage do
      bin.install "brb-v#{version}.sh" => "brb.sh"
    end
  end

  def caveats
    <<~EOS
      Optional tools for scratched-disc salvage and automatic drive mounting
      (ddrescue/gddrescue, udisks2, eject) are best installed from your Linux
      distribution's package manager.
    EOS
  end

  test do
    assert_match "brb #{version}", shell_output("#{bin}/brb version")
    assert_match "brb.sh #{version}", shell_output("#{bin}/brb.sh help")
  end
end
