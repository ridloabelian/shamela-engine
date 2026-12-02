package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ridloabelian/shamela-engine/internal/testutil"
)

func TestCLISubcommands(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	dbPath := st.Path()
	ctx := context.Background()

	runCLI := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		err := run(ctx, args, &out, &errBuf)
		return out.String(), err
	}

	t.Run("version", func(t *testing.T) {
		out, err := runCLI("version")
		if err != nil || !strings.Contains(out, "shamela-engine") {
			t.Fatalf("version failed: err=%v out=%q", err, out)
		}
	})

	t.Run("pack list --json", func(t *testing.T) {
		out, err := runCLI("pack", "list", "--json")
		if err != nil {
			t.Fatalf("pack list err: %v", err)
		}
		var packs []map[string]any
		if err := json.Unmarshal([]byte(out), &packs); err != nil {
			t.Fatalf("invalid pack list JSON: %v", err)
		}
		if len(packs) != 5 {
			t.Fatalf("got %d packs, want 5", len(packs))
		}
	})

	t.Run("search with flags after positional query", func(t *testing.T) {
		out, err := runCLI("search", "الطهارة", "--db", dbPath, "--madhhab", "shafii", "--json")
		if err != nil {
			t.Fatalf("search err: %v", err)
		}
		if !strings.Contains(out, `"canonical_uri": "shamela:`) {
			t.Fatalf("unexpected search output: %s", out)
		}
	})

	t.Run("page context", func(t *testing.T) {
		out, err := runCLI("page", "1446", "143", "--vol", "2", "--context", "1", "--db", dbPath, "--json")
		if err != nil {
			t.Fatalf("page err: %v", err)
		}
		if !strings.Contains(out, `"canonical_uri": "shamela:1446:2:143"`) {
			t.Fatalf("unexpected page output: %s", out)
		}
	})

	t.Run("cite book and quran", func(t *testing.T) {
		out, err := runCLI("cite", "1446", "143", "--vol", "2", "--db", dbPath)
		if err != nil || !strings.Contains(out, "shamela:1446:2:143") {
			t.Fatalf("cite book failed: err=%v out=%q", err, out)
		}
		outQ, err := runCLI("cite", "--uri", "quran:2:255", "--db", dbPath, "--style", "academic")
		if err != nil || !strings.Contains(outQ, "quran:2:255") {
			t.Fatalf("cite quran failed: err=%v out=%q", err, outQ)
		}
	})
}
