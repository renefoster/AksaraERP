package api

import (
	"context"
	"log"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

type logLines chan string

func (l logLines) Write(p []byte) (int, error) {
	l <- string(p)
	return len(p), nil
}

func TestBackgroundSurvivesAPanic(t *testing.T) {
	lines := make(logLines, 1)
	logger, flags := slog.Default(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(logger)
		log.SetOutput(os.Stderr) // SetDefault also redirected package log
		log.SetFlags(flags)
	})
	slog.SetDefault(slog.New(slog.NewTextHandler(lines, nil)))

	Background(func(context.Context) { panic("boom") })
	select {
	case line := <-lines:
		if !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "boom") || !strings.Contains(line, "router_test.go") {
			t.Fatalf("want the panic and its stack, got %s", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the panic was not logged")
	}

	ran := make(chan struct{})
	Background(func(context.Context) { close(ran) })
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the next job did not run")
	}
}
