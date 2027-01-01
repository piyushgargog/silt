class Siltpm < Formula
  desc "Silt (CLI: siltpm) — local-first terminal project manager with agent-native snapshot VCS"
  homepage "https://github.com/piyushgargog/silt"
  license "MIT"
  version "REPLACE_WITH_TAG"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/piyushgargog/silt/releases/download/vREPLACE_WITH_TAG/siltpm-darwin-arm64.tar.gz"
      sha256 "REPLACE_WITH_ARM64_SHA256"
    else
      url "https://github.com/piyushgargog/silt/releases/download/vREPLACE_WITH_TAG/siltpm-darwin-amd64.tar.gz"
      sha256 "REPLACE_WITH_AMD64_SHA256"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/piyushgargog/silt/releases/download/vREPLACE_WITH_TAG/siltpm-linux-arm64.tar.gz"
      sha256 "REPLACE_WITH_LINUX_ARM64_SHA256"
    else
      url "https://github.com/piyushgargog/silt/releases/download/vREPLACE_WITH_TAG/siltpm-linux-amd64.tar.gz"
      sha256 "REPLACE_WITH_LINUX_AMD64_SHA256"
    end
  end

  def install
    bin.install "siltpm"
    bin.install "siltpmd"
  end

  test do
    assert_match "siltpm version", shell_output("#{bin}/siltpm --version")
  end
end
