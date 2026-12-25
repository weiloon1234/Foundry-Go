package application_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/config"
	"github.com/weiloon1234/Foundry-Go/config/toml"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/secret"
)

const settingCanary = "private-value"

// printed returns what a console command prints for a failure.
func printed(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("the settings were accepted")
	}
	var output strings.Builder
	if code := cli.Report(&output, err); code != cli.Status(err) || code == cli.Success {
		t.Fatalf("exit code %d", code)
	}
	if strings.Contains(output.String(), settingCanary) {
		t.Fatalf("a configured value was printed: %s", output.String())
	}
	return strings.TrimSuffix(output.String(), "\n")
}

func TestSettingsFileMistakesNameTheSettingAndThePlace(t *testing.T) {
	const connection = "[services.database.connections.primary.primary]\n"
	for _, test := range []struct{ name, document, want string }{
		{"misspelt key", "[http.server]\nadress = \"private-value\"\n", "invalid: unknown configuration field http.server.adress in configuration; did you mean http.server.address?"},
		{"misspelt section", "[htp.server]\naddress = \"private-value\"\n", "invalid: unknown configuration field htp in configuration; did you mean http?"},
		{"unrelated key", "[http.server]\nzebra = \"private-value\"\n", "invalid: unknown configuration field http.server.zebra in configuration"},
		{"key that is no name", "[http.server]\n\"private-value key\" = 1\n", "invalid: unknown configuration field http.server.? in configuration: its name is not one word of at most 64 letters, digits, _ and -"},
		{"key that is too long", "[http.server]\n" + strings.Repeat("private-value", 5) + " = 1\n", "invalid: unknown configuration field http.server.? in configuration: its name is not one word of at most 64 letters, digits, _ and -"},
		{"value for a section", "[http]\nserver = \"private-value\"\n", "invalid: invalid configuration field http.server from configuration: expected a section with settings below it, not a value"},
		{"missing quotes", "[http.server]\naddress = private-value\n", "invalid: cannot parse TOML configuration from configuration at line 2, column 11"},
		{"defined twice", "[http.server]\naddress = \"private-value\"\naddress = \"private-value\"\n", "invalid: cannot parse TOML configuration from configuration at line 3, column 1: this setting or section is already defined above"},
		{"unfinished list", "[http]\n\nx = [\"private-value\",\n", "invalid: cannot parse TOML configuration from configuration at line 3, column 22"},
		{"wrong type", "[http.server]\nmax_connections = \"private-value\"\n", "invalid: cannot decode configuration field http.server.max_connections from configuration: expected a whole number"},
		{"wrong duration", "[http.server]\nread_timeout = \"private-value\"\n", "invalid: cannot decode configuration field http.server.read_timeout from configuration: expected a duration such as \"30s\""},
		{"misspelt key of a connection", connection + "hst = \"private-value\"\n", "invalid: unknown configuration field services.database.connections.primary.primary.hst in configuration; did you mean services.database.connections.primary.primary.host?"},
		{"wrong type in a connection", connection + "port = \"private-value\"\n", "invalid: cannot decode configuration field services.database.connections.primary.primary.port from configuration: expected a whole number from 0 to 65535"},
	} {
		t.Run(test.name, func(t *testing.T) {
			schema, err := application.SettingsConfigSchema()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "app.toml")
			if err := os.WriteFile(path, []byte(test.document), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err = toml.LoadFile(path, schema, application.DefaultSettings(), config.Inputs[application.Settings]{}, toml.Options{})
			if got := printed(t, err); got != test.want {
				t.Fatalf("got  %s\nwant %s", got, test.want)
			}
		})
	}
	t.Run("missing file", func(t *testing.T) {
		schema, err := application.SettingsConfigSchema()
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = toml.LoadFile(filepath.Join(t.TempDir(), settingCanary+".toml"), schema, application.DefaultSettings(), config.Inputs[application.Settings]{}, toml.Options{})
		if got := printed(t, err); got != "invalid: cannot load TOML configuration file: the file does not exist" {
			t.Fatal(got)
		}
	})
}

func TestEnvironmentMistakesNameTheSettingAndTheSource(t *testing.T) {
	const connections = "SERVICES__DATABASE__CONNECTIONS"
	for _, test := range []struct{ name, variable, value, want string }{
		{"wrong type", "HTTP__SERVER__MAX_CONNECTIONS", settingCanary, "invalid: cannot decode configuration field http.server.max_connections from %s: expected a whole number"},
		{"misspelt key of a connection", connections, `{"primary":{"primary":{"hst":"private-value"}}}`, "invalid: unknown configuration field services.database.connections.primary.primary.hst in %s; did you mean services.database.connections.primary.primary.host?"},
		{"wrong type in a connection", connections, `{"primary":{"primary":{"port":"private-value"}}}`, "invalid: cannot decode configuration field services.database.connections.primary.primary.port from %s: expected a whole number from 0 to 65535"},
	} {
		load := func(t *testing.T, inputs config.Inputs[application.Settings]) string {
			t.Helper()
			schema, err := application.SettingsConfigSchema()
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = schema.Load(application.DefaultSettings(), inputs)
			return printed(t, err)
		}
		t.Run(test.name+" in a variable", func(t *testing.T) {
			got := load(t, config.Inputs[application.Settings]{Environment: func(name string) (string, bool) { return test.value, name == test.variable }})
			if want := strings.ReplaceAll(test.want, "%s", "environment:"+test.variable); got != want {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
		})
		t.Run(test.name+" in an environment file", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "production.env")
			if err := os.WriteFile(path, []byte(test.variable+"='"+test.value+"'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got := load(t, config.Inputs[application.Settings]{EnvFile: config.EnvFile{Path: path, Name: "production.env"}})
			if want := strings.ReplaceAll(test.want, "%s", "env-file:production.env:1:"+test.variable); got != want {
				t.Fatalf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestSettingsThatDoNotFitNameTheSettingAndTheMissingEntry(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*application.Settings)
		want   string
	}{
		{"blank connection", func(s *application.Settings) {
			s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": infrastructure.DefaultConnectionSettings()}
		}, "services.database.connections.default.primary: invalid: PostgreSQL needs a value for host, database, user"},
		{"wrong choice in a connection", func(s *application.Settings) {
			c := infrastructure.DefaultConnectionSettings()
			c.Primary.Host, c.Primary.Database, c.Primary.User, c.Primary.TLS = "localhost", "app", "app", settingCanary
			s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": c}
		}, "services.database.connections.default.primary: invalid: PostgreSQL tls must be verify-full, require or disable"},
		{"wrong default connection", func(s *application.Settings) {
			s.Services.Database.Default, s.Services.Database.Connections = "mian", infrastructure.DatabaseConnections{"main": infrastructure.DefaultConnectionSettings()}
		}, "missing: services.database.default selects \"mian\", which is not in services.database.connections"},
		{"no default connection", func(s *application.Settings) {
			s.Services.Database.Default, s.Services.Database.Connections = "", infrastructure.DatabaseConnections{"main": infrastructure.DefaultConnectionSettings()}
		}, "missing: services.database.default does not select an entry of services.database.connections"},
		{"wrong schema of a connection", func(s *application.Settings) {
			c := infrastructure.DefaultConnectionSettings()
			c.Primary.Schema = settingCanary
			s.Services.Database.Default, s.Services.Database.Connections = "main", infrastructure.DatabaseConnections{"main": c}
		}, "invalid: services.database.connections.main.primary.schema requires a valid PostgreSQL schema"},
		{"wrong schema of a feature", func(s *application.Settings) {
			s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": infrastructure.DefaultConnectionSettings()}
			s.Features.OutboundCapture.Schema = settingCanary
		}, "invalid: features.outbound_capture requires a valid PostgreSQL schema"},
		{"reference to a missing connection", func(s *application.Settings) {
			s.Services.Coordination.Enabled, s.Services.Coordination.Driver, s.Services.Coordination.Redis = true, infrastructure.RedisCoordination, "delivry"
		}, "missing: services.coordination.redis selects \"delivry\", which is not in services.redis.connections"},
		{"blank Redis connection", func(s *application.Settings) {
			c := infrastructure.DefaultRedisConnectionSettings()
			c.Password = secret.New(settingCanary)
			s.Services.Redis.Default, s.Services.Redis.Connections = "delivery", infrastructure.RedisConnections{"delivery": c}
		}, "services.redis.connections.delivery: invalid: Redis needs a value for host"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := settings()
			test.change(&s)
			_, err := application.New(s, quiet()).HTTP(plainRoutes).Build(t.Context())
			if got := printed(t, err); got != test.want {
				t.Fatalf("got  %s\nwant %s", got, test.want)
			}
		})
	}
}
