# Maintainer release process

The [Actions workflow](https://github.com/rob-didio/jellyfin-adaptive-gateway/actions/workflows/ci.yml) tests pull requests to main, pushes to main and version tags. Run it manually for a dry run. Branch builds and manual runs only produce a temporary Actions artifact. A tag push is the publication step.

1. Update the root `VERSION` file without a leading v. Use a stable value like `1.0.0` or a preview like `0.2.0-beta.1`. Update the example filenames in INSTALL.md. Keep secrets, test configurations and local histories out of the public tree.
2. Run `go test ./...`, `go vet ./...` and `docker compose config --quiet`. From a clean commit with Go 1.25+, .NET 10, Python 3.10+ and Git, run `python scripts/package.py --plugin --source` followed by `python scripts/verify_packages.py`.
3. Merge the reviewed changes into the public main branch. Check both OS test jobs and the package job. Download the **verified-downloads** artifact and test the target installation paths.
4. From a clean clone of the public repository, tag the verified main commit. For example, use `git tag v0.2.0-beta.1 origin/main` then `git push origin refs/tags/v0.2.0-beta.1`. Push just the new tag.
5. The tag must match VERSION and point to a commit on main. A separate job with write access publishes only after all checks pass. Alpha, beta and rc versions are marked as prereleases and keep the latest stable release intact. The Docker image is built for verification only.
6. Verify the release page, checksums, installation links and anonymous downloads. Never move an existing release tag or overwrite published binaries. If a failed upload leaves a draft, inspect the draft before retrying.

The release contains Windows and Linux x64 packages, a dashboard ZIP, a source ZIP and SHA256SUMS. The project archives include the license. The manifest covers the four uploaded archives. GitHub's auto-generated source downloads are separate.
