package buildcontroller

// buildImageDigests pins the images kuso picks for a build Job, keyed by
// the exact tag. The buildkit client holds the registry-wide push
// credential and the others run with the source tree or the build env, so
// a re-pushed upstream tag must not reach them. hack/release.sh resolves
// each key's registry digest on every ship and rewrites the value; an
// empty value (a dev build) runs the tag. Keys are literals so release.sh
// can find them; TestBuildImageDigestsCoverDefaults keeps them in step
// with the defaults. A spec naming one of these exact tags (static
// services are created with node:22-alpine) gets the pin too; any other
// image a user names runs as given.
var buildImageDigests = map[string]string{
	"moby/buildkit:v0.35.2":                  "sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c",
	"busybox:1.38":                           "sha256:850f8d5ddea5167d5818f023fbbf809d9dcffc9d3c844e597e26b27b401ab7d5",
	"ghcr.io/sislelabs/kuso-env-detect:v2":   "sha256:011cf7978064ed5b75d40c8ff094e562a2d47a2ee37f9cf205aca5a8b37a4c44",
	"ghcr.io/sislelabs/kuso-nixpacks:1.41.0": "sha256:827a8a15a79dd16426704fc042850a9f2827851f0afc1c920180728ca96c56e6",
	"node:20-alpine":                         "sha256:fb4cd12c85ee03686f6af5362a0b0d56d50c58a04632e6c0fb8363f609372293",
	"node:22-alpine":                         "sha256:83d923b3c7447fd998cbada9d918d67f64efc7375a104f4ce681f0e8cd496400",
	"nginx:1.30-alpine":                      "sha256:83cc137be6094da4a311e2882a048eb15d463ff06250f4c05dd611d27468bdce",
	"buildpacksio/lifecycle:0.21.32":         "sha256:6b6846a64f27ef0a6b1db26248f0c38a30c4b00f90a1e813962aa610c9c431b5",
}

// pinnedImage returns ref@digest when ref is a pinned tag, else ref.
func pinnedImage(ref string) string {
	if d := buildImageDigests[ref]; d != "" {
		return ref + "@" + d
	}
	return ref
}
