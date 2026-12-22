package console

import (
	"slices"
	"testing"
)

func TestMaintenanceConfiguration(t *testing.T) {
	files := configArgs{"a.toml", "b.env"}
	for _, test := range []struct {
		name   string
		args   []string
		want   []string
		config configArgs
		usage  bool
	}{
		{name: "deploy order", args: []string{"down", "--config", "a.toml", "--env-file", "b.env", "--retry", "60", "--message", "x y"}, want: []string{"down", "--retry", "60", "--message", "x y"}, config: files},
		{name: "local order", args: []string{"down", "--retry", "60", "--with-secret"}, want: []string{"down", "--retry", "60", "--with-secret"}},
		{name: "equals", args: []string{"up", "--config=a.toml", "--env-file=b.env"}, want: []string{"up"}, config: files},
		{name: "single dash", args: []string{"down", "-config", "a.toml", "-env-file", "b.env", "--help"}, want: []string{"down", "--help"}, config: files},
		{name: "dangling config", args: []string{"down", "--config"}, usage: true},
		{name: "dangling env", args: []string{"up", "--config=a.toml", "--env-file"}, usage: true},
		{name: "status", args: []string{"maintenance:status", "--config=a.toml", "--env-file=b.env", "--format", "json"}, want: []string{"maintenance:status", "--format", "json"}, config: files},
		{name: "stop at framework flag", args: []string{"down", "--retry", "60", "--config", "a.toml"}, want: []string{"down", "--retry", "60", "--config", "a.toml"}},
		{name: "stop at positional", args: []string{"down", "extra", "--env-file=b.env"}, want: []string{"down", "extra", "--env-file=b.env"}},
		{name: "stop at terminator", args: []string{"down", "--", "--config=a.toml"}, want: []string{"down", "--", "--config=a.toml"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, config, err := maintenanceConfiguration(test.args)
			if test.usage {
				if err == nil {
					t.Fatal("accepted")
				}
				return
			}
			if err != nil || !slices.Equal(got, test.want) || config != test.config {
				t.Fatalf("got %v %+v (%v)", got, config, err)
			}
		})
	}
}
