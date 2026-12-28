package kusoCli

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Instance is one kuso server the CLI knows about. Stored in
// ~/.kuso/kuso.yaml under "instances:" so a developer can switch
// between (e.g.) staging + production with `kuso remote select`.
//
// Name is the map key in the config file; ApiUrl is what we hit. The
// IacBaseDir is where `kuso init` writes its kuso.yml — kept on the
// instance entry so different instances can target different folders
// in the same repo without colliding.
type Instance struct {
	Name       string `json:"-" yaml:"-"`
	ApiUrl     string `yaml:"apiurl"`
	IacBaseDir string `yaml:"iacBaseDir,omitempty"`
	ConfigPath string `json:"-" yaml:"-"`
}

// savedInstances is what ~/.kuso/kuso.yaml holds: the instances this machine
// knows and the one commands talk to.
type savedInstances struct {
	byName   map[string]Instance
	selected string
}

// saved is loaded once by Execute.
var saved savedInstances

// names lists the saved instances alphabetically.
func (s *savedInstances) names() []string {
	return slices.Sorted(maps.Keys(s.byName))
}

// current is the selected instance, zero when none is.
func (s *savedInstances) current() Instance { return s.byName[s.selected] }

// put saves an instance under name, replacing one already there, and
// selects it. Tokens are stored by the lower-cased name, so two names that
// differ only in case would send one server's token to the other.
func (s *savedInstances) put(name, apiURL string) error {
	for _, other := range s.names() {
		if other != name && strings.EqualFold(other, name) {
			return fmt.Errorf("instance %q exists already, and names that differ only in case would share one token; pick another name, or remove it with `kuso remote delete %s`", other, other)
		}
	}
	if s.byName == nil {
		s.byName = map[string]Instance{}
	}
	s.byName[name] = Instance{Name: name, ApiUrl: apiURL, IacBaseDir: ".kuso", ConfigPath: defaultConfigPath()}
	s.selected = name
	return nil
}

// remove forgets an instance; if it was the selected one, none is.
func (s *savedInstances) remove(name string) {
	delete(s.byName, name)
	if s.selected == name {
		s.selected = ""
	}
}
