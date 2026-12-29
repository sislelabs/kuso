# Release signing keys

Every release carries `release.json.sig` and `SHA256SUMS.sig`, Ed25519 signatures made on the maintainer's machine. kuso-server, the CLI and both install scripts refuse a release that none of their trusted keys signed.

- Trusted public keys: the lines of `server-go/internal/updater/releasekey.pub`. The CLI, `hack/install.sh` and `hack/install-cli.sh` hold copies, and `make ship` stops when they differ.
- Private keys: `~/.kuso/release-keys/release.pem`, which signs, and optionally `release-2.pem`, the spare. Neither is in git.

An install learns about a new or revoked key only from a release it accepts, so a spare has to be trusted before it is needed.

## Set up once

1. Protect the key with a passphrase. This writes `release.enc.pem` next to the key and leaves the original alone:

   ```bash
   security add-generic-password -s kuso-release-key -a "$USER" -w   # asks for the passphrase
   hack/release-keygen.sh --protect
   ```

   Back up `release.enc.pem` off the machine, then move it over `release.pem`. `make ship` reads the passphrase from the keychain item, from `KUSO_RELEASE_KEY_PASSPHRASE`, or asks for it.

2. Make a spare and trust it: `hack/release-keygen.sh --second`. Commit the changed files and ship. Move `release-2.pem` to a safe place off the machine; a thief who gets both keys leaves you with none. The keychain item has one passphrase, so give the spare the same one or pass `KUSO_RELEASE_KEY_PASSPHRASE`.

## A key leaked

Whoever has it can sign a release that installs accept, but still has to publish it on this repository's GitHub releases page.

1. Lock the GitHub account down: revoke tokens and sessions, and check the releases page for one you didn't make.
2. Stop trusting the key. With a trusted spare:

   ```bash
   hack/release-keygen.sh --revoke "<public key that leaked>"
   git commit -am "Revoke a leaked release key"
   KUSO_RELEASE_PRIVATE_KEY=<path>/release-2.pem make ship VERSION=vX.Y.Z BREAKING=no
   ```

3. Tell everyone who runs kuso to update. An install refuses the leaked key only once it runs that release.
4. Move the spare to `release.pem` and make a new spare.

Without a trusted spare, make one now with `--second`, and ship one release signed with the leaked key that trusts both. Then do the steps above. Until an install has taken both releases it still accepts the leaked key.

## The key is lost, not leaked

Sign with the spare: `KUSO_RELEASE_PRIVATE_KEY=<path>/release-2.pem make ship ...`, then revoke the lost key in the same way. With no spare, installs can't verify any further release. Each one needs a new key by hand: set `KUSO_RELEASE_PUBLIC_KEY` and `KUSO_RELEASE_PUBLIC_KEY_ROTATION=true` on kuso-server.
