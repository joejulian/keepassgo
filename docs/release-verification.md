# Verify release downloads

Download the release files you need and their `checksums.txt` manifest into
the same directory. Save the verification key as `cosign.pub` in that directory.
Get [`cosign.pub`](../cosign.pub) from a trusted KeePassGO source revision for
the release.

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
