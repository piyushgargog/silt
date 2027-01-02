# siltpm (npm wrapper)

Install Silt (`siltpm` + `siltpmd`) via npm:

```sh
npm install -g siltpm
# or run without installing:
npx siltpm --help
```

Downloads the matching prebuilt binary from [GitHub Releases](https://github.com/piyushgargog/silt/releases) and verifies its SHA-256 checksum against `SHA256SUMS.txt`.

Check the installation with `siltpm --version`. If npm reports a skipped postinstall or the executable is missing, see the [installation checks](https://piyushgargog.github.io/silt/docs/install.html#troubleshoot-a-missing-npm-binary).