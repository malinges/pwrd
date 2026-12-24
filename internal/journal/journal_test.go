// SPDX-License-Identifier: GPL-3.0-or-later

package journal

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestIsStream(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	for stream, want := range map[string]bool{
		fmt.Sprintf("%d:%d", st.Dev, st.Ino):   true,
		fmt.Sprintf("%d:%d", st.Dev, st.Ino+1): false, // inherited from another service
		"":                                     false,
	} {
		if got := isStream(f, stream); got != want {
			t.Errorf("isStream(%q) = %t", stream, got)
		}
	}
	t.Setenv("JOURNAL_STREAM", "1:1")
	NewLogger(f).Info("hello")
	if b, _ := os.ReadFile(f.Name()); !strings.Contains(string(b), "msg=hello") {
		t.Errorf("with an inherited JOURNAL_STREAM, stderr got %q", b)
	}
}

// recorder keeps the records it handles.
type recorder struct{ records *[]slog.Record }

func (r recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r recorder) Handle(_ context.Context, rec slog.Record) error {
	*r.records = append(*r.records, rec)
	return nil
}
func (r recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r recorder) WithGroup(string) slog.Handler      { return r }

func TestTextInMessage(t *testing.T) {
	var records []slog.Record
	log := slog.New(textInMessage{recorder{&records}})
	log.Error("pwrd failed", "err", "/etc/pwrd/pwrd.toml: unknown keys:\nfoo", "n", 3)
	if len(records) != 1 {
		t.Fatal("no record")
	}
	want := `pwrd failed err="/etc/pwrd/pwrd.toml: unknown keys:\nfoo" n=3`
	if got := records[0].Message; got != want {
		t.Errorf("message = %q, want %q", got, want)
	}
	if records[0].NumAttrs() != 2 {
		t.Errorf("fields dropped: %d", records[0].NumAttrs())
	}
}
