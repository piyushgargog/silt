# siltpm (pip / pipx / uv wrapper)

Install Silt (`siltpm` + `siltpmd`) with Python tooling:

```sh
pip install siltpm
# or isolated:
pipx install siltpm
uv tool install siltpm
```

On first launch, downloads the matching release binary from [GitHub Releases](https://github.com/piyushgargog/silt/releases), verifies its SHA-256 digest against `SHA256SUMS.txt`, and caches it locally.
