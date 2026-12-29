#!/usr/bin/env python3
"""Tests of hack/release-key.sh and hack/release-keygen.sh, on throwaway keys
in a copy of the few files they touch. Run: python3 hack/release_key_test.py"""
import os
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PUB = "server-go/internal/updater/releasekey.pub"
FILES = [
    "hack/release-key.sh", "hack/release-keygen.sh", "hack/install.sh", "hack/install-cli.sh", PUB,
    "cli/cmd/kusoCli/releasekey.pub",
    "server-go/internal/installscripts/scripts/install.sh", "server-go/internal/installscripts/scripts/install-cli.sh",
]


class ReleaseKeyTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.dir)
        self.keys = os.path.join(self.dir, "keys")
        for f in FILES:
            os.makedirs(os.path.dirname(os.path.join(self.dir, f)), exist_ok=True)
            shutil.copy(os.path.join(ROOT, f), os.path.join(self.dir, f))
        for f in (PUB, "cli/cmd/kusoCli/releasekey.pub"):
            open(os.path.join(self.dir, f), "w").close()

    def run_bash(self, *argv, passphrase=None):
        # A PATH without `security`, so no real keychain item is found.
        bin_dir = os.path.join(self.dir, "bin")
        os.makedirs(bin_dir, exist_ok=True)
        stub = os.path.join(bin_dir, "security")
        with open(stub, "w") as fh:
            fh.write("#!/bin/sh\nexit 44\n")
        os.chmod(stub, 0o755)
        env = {"PATH": bin_dir + ":" + os.environ["PATH"], "HOME": self.dir, "KUSO_KEYS_DIR": self.keys}
        if passphrase is not None:
            env["KUSO_RELEASE_KEY_PASSPHRASE"] = passphrase
        r = subprocess.run(["bash", *argv], cwd=self.dir, env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True)
        return r.returncode, r.stdout + r.stderr

    def keygen(self, *args, passphrase=None):
        return self.run_bash("hack/release-keygen.sh", *args, passphrase=passphrase)

    def sign(self, key, passphrase=None):
        script = f'''set -euo pipefail; source hack/release-key.sh
            release_key_unlock {key}; echo payload > p; release_key_sign {key} p > p.sig
            env | grep -c PASS || true
            openssl base64 -d -A -in p.sig -out p.raw
            release_key_openssl pkey -in {key} -pubout -out p.pub
            openssl pkeyutl -verify -pubin -inkey p.pub -rawin -in p -sigfile p.raw'''
        return self.run_bash("-c", script, passphrase=passphrase)

    def trusted(self):
        """The trusted keys, after checking that every copy has the same."""
        with open(os.path.join(self.dir, PUB)) as fh:
            keys = fh.read().split()
        for f in FILES[2:]:
            with open(os.path.join(self.dir, f)) as fh:
                text = fh.read()
            if f.endswith(".sh"):
                text = re.search(r'^(?:KUSO_)?RELEASE_PUBKEY="([^"$]*)"$', text, re.M).group(1)
            self.assertEqual(text.split(), keys, f)
        return keys

    def test_spare_key_and_revoking_one(self):
        rc, out = self.keygen(passphrase="one")
        self.assertEqual(rc, 0, out)
        first = self.trusted()
        self.assertEqual(len(first), 1)
        rc, out = self.keygen("--revoke", first[0])
        self.assertNotEqual(rc, 0)
        self.assertEqual(self.trusted(), first, "the only key went")
        rc, out = self.keygen("--second", passphrase="two")
        self.assertEqual(rc, 0, out)
        both = self.trusted()
        self.assertEqual(both[:1], first)
        self.assertEqual(len(both), 2)
        rc, out = self.keygen(passphrase="one")  # again: nothing is lost
        self.assertEqual((rc, self.trusted()), (0, both), out)
        rc, out = self.keygen("--revoke", first[0])
        self.assertEqual((rc, self.trusted()), (0, both[1:]), out)
        # The spare still signs; the first key's file is untouched.
        self.assertEqual(self.sign("keys/release-2.pem", "two")[0], 0)
        self.assertTrue(os.path.exists(os.path.join(self.keys, "release.pem")))

    def test_passphrase(self):
        self.assertEqual(self.keygen(passphrase="s3cret")[0], 0)
        rc, out = self.sign("keys/release.pem", "s3cret")
        self.assertEqual(rc, 0, out)
        self.assertEqual(out.split()[0], "0", "the passphrase is in the environment of child processes")
        for wrong in ("nope", None):
            rc, out = self.sign("keys/release.pem", wrong)
            self.assertNotEqual(rc, 0, out)
        self.assertNotEqual(self.keygen("--second")[0], 0, "a key without a passphrase nobody asked for")

    def test_protect_keeps_the_original(self):
        self.assertEqual(self.keygen("--no-passphrase")[0], 0)
        self.assertEqual(self.sign("keys/release.pem")[0], 0)
        with open(os.path.join(self.keys, "release.pem")) as fh:
            plain = fh.read()
        rc, out = self.keygen("--protect", passphrase="s3cret")
        self.assertEqual(rc, 0, out)
        with open(os.path.join(self.keys, "release.pem")) as fh:
            self.assertEqual(fh.read(), plain)
        self.assertEqual(self.sign("keys/release.enc.pem", "s3cret")[0], 0)
        self.assertNotEqual(self.sign("keys/release.enc.pem", "nope")[0], 0)

    def test_a_missing_key_is_not_replaced(self):
        self.assertEqual(self.keygen("--no-passphrase")[0], 0)
        os.remove(os.path.join(self.keys, "release.pem"))
        was = self.trusted()
        self.assertNotEqual(self.keygen("--no-passphrase")[0], 0)
        self.assertEqual(self.trusted(), was)


if __name__ == "__main__":
    unittest.main()
