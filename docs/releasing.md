# Releasing

A release is a version tag. Pushing `v0.1.0-alpha.1` runs
`.github/workflows/release.yml`, which:

1. runs all three modules' tests;
2. builds the archives with `go run ./tooling/release -version <tag>`:
   `fiig` for linux, darwin (amd64, arm64) and windows (amd64), each with
   the README, license, guides, and the getting-started example, plus
   `SHA256SUMS`;
3. builds the IntelliJ plugin, `fiig-intellij-<tag>.zip` (ADR 0090);
4. writes an SPDX SBOM, `fiig-<tag>.spdx.json`, and signs build provenance
   for every file;
5. publishes them as a GitHub pre-release whose notes are the tag's section
   of `CHANGELOG.md` (`## <tag>`), or a standard line when it has none;
6. pushes the image `ghcr.io/<owner>/fiig:<tag>` for linux/amd64 and
   linux/arm64, with its SBOM and signed provenance.

Anyone can check a download or the image came from this workflow:

```
gh attestation verify fiig-v0.1.0-alpha.4.2-linux-amd64.tar.gz --repo ElephantRyan/fiig-lang
gh attestation verify oci://ghcr.io/elephantryan/fiig:v0.1.0-alpha.4.2 --repo ElephantRyan/fiig-lang
```

To build the archives locally, from the repository root (Go only, no other
tools):

```
go run ./tooling/release -version v0.1.0-alpha.1 -out dist
```

`-targets linux/amd64` builds one platform.

Each toolchain carries one Unicode version, which decides a string's
`length()` and case mapping (ADR 0067 §1); `fiig version` prints it. It is
Go's `unicode.Version`, and `compiler/text`'s tables are generated from the
same version (`go generate ./compiler/text`; `TestVersionMatchesGo` fails
when a Go upgrade moves it). When it changes, the release notes say so.

Every push to `main` or to a release branch runs
`.github/workflows/ci.yml`: tests, vet, gofmt.

## Release branches

`main` is the last release. Work for the next one goes on a branch named
for it, `alpha.4.2` for `v0.1.0-alpha.4.2`, and not on `main`. When the
branch is ready and its CI is green, tag its last commit and fast-forward
`main` to it:

```
git tag v0.1.0-alpha.4.2 alpha.4.2
git push origin v0.1.0-alpha.4.2
git push origin alpha.4.2:main
```

Then open the next release's branch from it. A branch is never named
like a tag (`v0.1.0-alpha.4.2`), so `git` never has to guess which one
a name means.

Before tagging, replace the release's `(unreleased)` in `CHANGELOG.md`
with its date, and check an archive the way the alpha's exit criterion does:
unpack it on a machine (or a shell) with no Go on `PATH` and follow
`docs/getting-started.md` from the unpacked directory.
