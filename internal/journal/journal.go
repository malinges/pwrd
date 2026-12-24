// SPDX-License-Identifier: GPL-3.0-or-later

// Package journal builds pwrd's logger.
package journal

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"

	slogjournal "github.com/systemd/slog-journal"
)

// NewLogger logs to the journal when stderr is connected to it, as in a
// systemd service, and as text to stderr otherwise.
func NewLogger(stderr *os.File) *slog.Logger {
	text := slog.New(slog.NewTextHandler(stderr, nil))
	if !isStream(stderr, os.Getenv("JOURNAL_STREAM")) {
		return text
	}
	h, err := slogjournal.NewHandler(&slogjournal.Options{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			a.Key = strings.ToUpper(a.Key)
			return a
		},
	})
	if err != nil {
		text.Warn("journal unavailable, logging to stderr", "err", err)
		return text
	}
	return slog.New(textInMessage{h})
}

// isStream reports whether f is the stream JOURNAL_STREAM names, as
// "device:inode". The variable being set isn't enough: programs started from
// a service, such as a terminal's shell, inherit it (see systemd.exec(5)).
func isStream(f *os.File, stream string) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && stream == fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

// textInMessage appends a record's attributes to its message as key=value,
// as the text handler prints them, and still passes them on as journal
// fields. Without it, "journalctl -u pwrd" shows "pwrd failed" and hides the
// error in a field only -o verbose displays.
type textInMessage struct{ slog.Handler }

func (h textInMessage) Handle(ctx context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		v := a.Value.String()
		if strings.ContainsAny(v, " \t\n\"=") || v == "" {
			v = strconv.Quote(v)
		}
		fmt.Fprintf(&b, " %s=%s", a.Key, v)
		return true
	})
	out := slog.NewRecord(r.Time, r.Level, b.String(), r.PC)
	r.Attrs(func(a slog.Attr) bool { out.AddAttrs(a); return true })
	return h.Handler.Handle(ctx, out)
}

func (h textInMessage) WithAttrs(as []slog.Attr) slog.Handler {
	return textInMessage{h.Handler.WithAttrs(as)}
}

func (h textInMessage) WithGroup(name string) slog.Handler {
	return textInMessage{h.Handler.WithGroup(name)}
}
