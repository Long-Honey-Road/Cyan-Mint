package toolmcp

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	ID  string `toml:"id"`
	URL string `toml:"url"`
}

var connectionID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func LoadConfig(r io.Reader) ([]Config, error) {
	var file struct {
		Version     int      `toml:"format_version"`
		Connections []Config `toml:"connections"`
	}
	if err := toml.NewDecoder(r).DisallowUnknownFields().Decode(&file); err != nil {
		return nil, fmt.Errorf("decode MCP config: %w", err)
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("unsupported MCP config format_version %d", file.Version)
	}
	ids := make(map[string]bool)
	for _, cfg := range file.Connections {
		if _, err := cfg.endpoint(); err != nil {
			return nil, err
		}
		if ids[cfg.ID] {
			return nil, fmt.Errorf("duplicate MCP connection ID %q", cfg.ID)
		}
		ids[cfg.ID] = true
	}
	return file.Connections, nil
}

func (cfg Config) endpoint() (string, error) {
	if !connectionID.MatchString(cfg.ID) {
		return "", errors.New("invalid MCP connection ID")
	}
	endpoint, err := url.Parse(cfg.URL)
	if err != nil || !validEndpoint(endpoint) {
		return "", fmt.Errorf("MCP connection %q needs HTTPS or loopback HTTP, without credentials or fragment", cfg.ID)
	}
	return endpoint.String(), nil
}

func validEndpoint(endpoint *url.URL) bool {
	if endpoint.Opaque != "" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return false
	}
	switch endpoint.Scheme {
	case "https":
		return true
	case "http":
		return net.ParseIP(endpoint.Hostname()).IsLoopback()
	default:
		return false
	}
}
