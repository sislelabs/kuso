// Package deploy embeds the platform manifests so kuso-server can compare
// what is running with what its release ships.
package deploy

import "embed"

//go:embed *.yaml
var FS embed.FS
