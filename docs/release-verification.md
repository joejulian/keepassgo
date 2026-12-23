# Verify release downloads

Download the files you need and their `checksums.txt` manifest from the release
page for the tag, including for historical rebuilds. The release is the only
audited output; the Actions artifacts for current runs contain unsigned build
inputs, not a second copy of the signed release. Keep the downloaded files in
the same directory. Get the verification key from the trusted source revision
that signed the release and save it as `cosign.pub` in your download directory.

For an [audited historical rebuild](../.gitea/workflows/rebuild-release.yml),
use [`cosign.pub`](../cosign.pub) from the trusted `main` tooling revision that
ran the rebuild. That revision signs the rebuilt artifacts for the historical tag.
The original `v0.8.3` tag has no key. Tags `v0.9.0` through `v0.9.7` carry
retired keys.

The current rebuild key comes from signed commit
`3b2e1e3f7e4efb881c314667f4e0dc1070570cbe`. From your download directory,
get that key from a trusted KeePassGO checkout:

```sh
git -C /path/to/keepassgo show 3b2e1e3f7e4efb881c314667f4e0dc1070570cbe:cosign.pub > cosign.pub
```

## Verify the checksum manifest

For releases with `checksums.txt.sigstore.json`, use Cosign 3:

```sh
cosign verify-blob --key cosign.pub --bundle checksums.txt.sigstore.json checksums.txt
```

For releases with `checksums.txt.sig`, you can use Cosign 2.6.6:

```sh
cosign verify-blob --key cosign.pub --rekor-url https://rekor.sigstore.dev \
  --signature checksums.txt.sig checksums.txt
```

The detached signature uses the Rekor v1 log. This command also applies to
older releases that have a detached signature but no bundle. For releases
without either signature, the checksums detect corruption but do not
authenticate the download.

## Verify the downloaded files

After Cosign verifies the manifest, check the files you downloaded:

```sh
sha256sum --check --ignore-missing checksums.txt
```

Confirm that the command reports `OK` for each file you intend to use.
