package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/daemon"
)

func TestJoinStartupErrorsDropsSiblingCancellation(t *testing.T) {
	root := errors.New("crispasr missing")
	if got := joinStartupErrors(root, context.Canceled); !errors.Is(got, root) || errors.Is(got, context.Canceled) {
		t.Fatalf("joinStartupErrors(root, canceled) = %v, want only root", got)
	}
	if got := joinStartupErrors(context.Canceled, root); !errors.Is(got, root) || errors.Is(got, context.Canceled) {
		t.Fatalf("joinStartupErrors(canceled, root) = %v, want only root", got)
	}
	if got := joinStartupErrors(context.Canceled, context.Canceled); !errors.Is(got, context.Canceled) {
		t.Fatalf("joinStartupErrors(canceled, canceled) = %v, want context.Canceled", got)
	}
}

func TestExitCodeForError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "nil", err: nil, want: 0},
		{name: "upgraded", err: daemon.ErrBinaryReplaced, want: exitUpgraded},
		{name: "permanent", err: daemon.ErrPermanentStartup, want: exitConfig},
		{name: "missing binary", err: &exec.Error{Name: "crispasr", Err: exec.ErrNotFound}, want: exitConfig},
		{name: "missing model", err: fmt.Errorf("stat: %w", os.ErrNotExist), want: exitConfig},
		{name: "transient", err: errors.New("connection reset"), want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := exitCodeForError(tc.err); got != tc.want {
				t.Fatalf("exitCodeForError(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}
