package version

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestVersionJSON(t *testing.T) {
	t.Cleanup(func() { ServerVersion = nil })
	run := func() (versionInfo, error) {
		var buf bytes.Buffer
		c := CliCommand()
		c.SetOut(&buf)
		c.SetArgs([]string{"-o", "json"})
		if err := c.Execute(); err != nil {
			return versionInfo{}, err
		}
		var got versionInfo
		return got, json.Unmarshal(buf.Bytes(), &got)
	}
	ServerVersion = func() (string, error) { return "v1.2.3 (https://kuso.example)", nil }
	if got, err := run(); err != nil || got.Version != GetVersion() || got.Server != "v1.2.3 (https://kuso.example)" || got.ServerError != "" {
		t.Errorf("got %+v, %v", got, err)
	}
	ServerVersion = func() (string, error) { return "", errors.New("not logged in") }
	if got, err := run(); err != nil || got.Server != "" || got.ServerError != "not logged in" {
		t.Errorf("got %+v, %v", got, err)
	}
}
