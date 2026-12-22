package logging_test

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/logging"
)

type formatFields struct {
	Public string `json:"public"`
	Hidden string `json:"-"`
	secret string
}

func formatRecords(t *testing.T, format logging.SinkFormat) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "application.log")
	sink, err := logging.PrepareSink(logging.SinkConfig{Driver: logging.File, Path: path, Level: slog.LevelInfo, Format: format, Rotation: logging.RotationConfig{Disabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	origin, err := (attribution.Origin{}).WithRequest(attribution.Request{ID: "request-123"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := attribution.WithContext(t.Context(), origin)
	if err != nil {
		t.Fatal(err)
	}
	ctx = logging.WithAttrs(ctx, slog.String("tenant", "t1"))
	logger := sink.Logger().With(slog.String("component", "orders"))
	logger.DebugContext(ctx, "below level")
	logger.InfoContext(ctx, "first line\nsecond line", slog.String("password", "password-canary"),
		slog.Group("authorization", slog.String("scheme", "group-canary")),
		slog.Any("fields", formatFields{Public: "shown", Hidden: "hidden-canary", secret: "private-canary"}),
		slog.Any("failure", errors.New("plain failure")))
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTextFormatKeepsRedactionLevelsAndAttributes(t *testing.T) {
	text := formatRecords(t, logging.TextFormat)
	if strings.Count(text, "\n") != 1 || strings.HasPrefix(text, "{") {
		t.Fatal("text sink did not write one plain line", text)
	}
	for _, expected := range []string{"level=INFO", `msg="first line\nsecond line"`, "component=orders", "context.tenant=t1", "correlation.request_id=request-123", "shown", `failure="plain failure"`, "password=[REDACTED]"} {
		if !strings.Contains(text, expected) {
			t.Fatal("missing", expected, text)
		}
	}
	for _, canary := range []string{"password-canary", "group-canary", "hidden-canary", "private-canary", "below level"} {
		if strings.Contains(text, canary) {
			t.Fatal("leaked", canary, text)
		}
	}
}

func TestEmptyFormatIsJSON(t *testing.T) {
	for _, format := range []logging.SinkFormat{"", logging.JSONFormat} {
		if text := formatRecords(t, format); !strings.HasPrefix(text, "{") || !strings.Contains(text, `"msg":"first line\nsecond line"`) {
			t.Fatal("default format changed", format, text)
		}
	}
}

func TestUnknownFormatIsRefusedNamingTheKey(t *testing.T) {
	settings := logging.DefaultChannelSettings()
	settings.Sink.Format = "yaml"
	_, err := logging.PrepareChannels("default", map[logging.ChannelName]logging.ChannelSettings{"default": settings}, nil)
	if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "log.channels.default.sink.format") {
		t.Fatal(err)
	}
	stack := logging.ChannelSettings{Sink: logging.SinkConfig{Driver: logging.Stack, Format: logging.TextFormat}, Stack: []logging.ChannelName{"default"}}
	if err := stack.Validate(); !errors.Is(err, fault.Invalid) {
		t.Fatal("stack selected a format", err)
	}
	custom := logging.ChannelSettings{Sink: logging.SinkConfig{Driver: logging.Custom, Format: logging.TextFormat}}
	if err := custom.Validate(); !errors.Is(err, fault.Invalid) {
		t.Fatal("custom channel selected a format", err)
	}
}
