package toolmcp

import (
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	configs, err := LoadConfig(strings.NewReader(`format_version = 1
[[connections]]
id = "test-service"
url = "http://127.0.0.1:6101/mcp"
`))
	if err != nil || len(configs) != 1 || configs[0].ID != "test-service" {
		t.Fatalf("configs = %+v, err = %v", configs, err)
	}
	for name, input := range map[string]string{
		"unknown field": `format_version = 1
[[connections]]
id = "alpha"
url = "https://example.com/a"
group = "allow"
`,
		"duplicate ID": `format_version = 1
[[connections]]
id = "alpha"
url = "https://example.com/a"
[[connections]]
id = "alpha"
url = "https://example.com/b"
`,
		"empty ID": `format_version = 1
[[connections]]
url = "https://example.com/a"
`,
		"plaintext outside loopback": `format_version = 1
[[connections]]
id = "alpha"
url = "http://example.com/a"
`,
		"embedded credentials": `format_version = 1
[[connections]]
id = "alpha"
url = "https://host-user:host-pass@example.com/a"
`,
		"unknown format": `format_version = 3`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(strings.NewReader(input)); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}
