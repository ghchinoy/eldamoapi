package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
	"github.com/ghchinoy/mcpkit/feedback"
	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFeedbackTool_OptInSelfHidingAndSinks(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	origOverride := feedbackSinkOverride
	origFS := firestoreClient
	t.Cleanup(func() {
		feedbackSinkOverride = origOverride
		firestoreClient = origFS
	})

	t.Run("self-hides when FEEDBACK_SINK is unset or off", func(t *testing.T) {
		feedbackSinkOverride = nil
		firestoreClient = nil
		t.Setenv("FEEDBACK_SINK", "")

		ctx := t.Context()
		srv := createMCPServer()
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
		ct, st := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			t.Fatalf("srv.Connect failed: %v", err)
		}
		cs, err := client.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("client.Connect failed: %v", err)
		}
		defer func() { _ = cs.Close() }()

		tools, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("ListTools failed: %v", err)
		}
		for _, tool := range tools.Tools {
			if tool.Name == feedback.DefaultToolName {
				t.Fatalf("send_feedback must self-hide when FEEDBACK_SINK is unset")
			}
		}
	})

	t.Run("jsonl sink records feedback and auto-captured metadata end-to-end", func(t *testing.T) {
		feedbackSinkOverride = nil
		firestoreClient = nil
		outPath := filepath.Join(t.TempDir(), "feedback.jsonl")
		t.Setenv("FEEDBACK_SINK", "jsonl")
		t.Setenv("FEEDBACK_FILE_PATH", outPath)

		ctx := t.Context()
		srv := createMCPServer()
		// Attach authenticated JWT claims via receiving middleware for in-memory test transport.
		srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				authCtx := context.WithValue(ctx, claimsKey, jwt.MapClaims{
					"sub":       "tester-uid",
					"client_id": "https://workbench.example/metadata.json",
					"scopes":    []any{"lexicon:read"},
				})
				return next(authCtx, method, req)
			}
		})

		client := mcp.NewClient(&mcp.Implementation{Name: "opencode-test", Version: "2.1.0"}, nil)
		ct, st := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			t.Fatalf("srv.Connect failed: %v", err)
		}
		cs, err := client.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("client.Connect failed: %v", err)
		}
		defer func() { _ = cs.Close() }()

		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: feedback.DefaultToolName,
			Arguments: map[string]any{
				"message":   "check_phonotactics caught *pelermbarnië cleanly!",
				"category":  "ux",
				"tool_name": "check_phonotactics",
				"rating":    5,
				"context":   map[string]string{"word_id": "1507132685", "candidate": "círdúnad", "reference": "Dúnedain"},
			},
		})
		if err != nil {
			t.Fatalf("CallTool(send_feedback) error: %v", err)
		}
		if res.IsError {
			t.Fatalf("CallTool(send_feedback) returned IsError: %+v", res.Content)
		}

		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("ReadFile(%s) failed: %v", outPath, err)
		}
		var entry feedback.Entry
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &entry); err != nil {
			t.Fatalf("unmarshal JSONL entry failed: %v (raw=%s)", err, string(raw))
		}
		if entry.Message != "check_phonotactics caught *pelermbarnië cleanly!" {
			t.Errorf("entry.Message = %q", entry.Message)
		}
		if entry.Category != "ux" || entry.ToolName != "check_phonotactics" || entry.Rating == nil || *entry.Rating != 5 {
			t.Errorf("unexpected entry metadata: %+v", entry)
		}
		if entry.Subject != "tester-uid" || entry.ClientID != "https://workbench.example/metadata.json" {
			t.Errorf("subject/client_id = (%q, %q), want (tester-uid, https://workbench.example/metadata.json)", entry.Subject, entry.ClientID)
		}
		if entry.ClientName != "opencode-test" || entry.ClientVersion != "2.1.0" {
			t.Errorf("clientInfo = (%q, %q), want (opencode-test, 2.1.0)", entry.ClientName, entry.ClientVersion)
		}
		if entry.ServerName != "eldamo-mcp-server" || entry.ServerVersion != eldamoServerVersion {
			t.Errorf("serverInfo = (%q, %q), want (eldamo-mcp-server, %s)", entry.ServerName, entry.ServerVersion, eldamoServerVersion)
		}
		if entry.Context["candidate"] != "círdúnad" || entry.Context["reference"] != "Dúnedain" {
			t.Errorf("UTF-8 diacritics stripped from context: got %+v", entry.Context)
		}
	})

	t.Run("rejects callers lacking lexicon:read scope without writing to sink", func(t *testing.T) {
		written := false
		feedbackSinkOverride = feedback.SinkFunc(func(_ context.Context, _ feedback.Entry) error {
			written = true
			return nil
		})

		ctx := t.Context()
		srv := createMCPServer()
		client := mcp.NewClient(&mcp.Implementation{Name: "unauth-client", Version: "1.0.0"}, nil)
		ct, st := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			t.Fatalf("srv.Connect failed: %v", err)
		}
		cs, err := client.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("client.Connect failed: %v", err)
		}
		defer func() { _ = cs.Close() }()

		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      feedback.DefaultToolName,
			Arguments: map[string]any{"message": "unauthenticated attempt"},
		})
		if err != nil {
			t.Fatalf("CallTool protocol err: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected IsError=true when caller lacks claims/lexicon:read")
		}
		if written {
			t.Fatalf("sink was written despite missing authorization")
		}
	})

	t.Run("resolveFeedbackSink validates env combinations and firestore doc serialization", func(t *testing.T) {
		feedbackSinkOverride = nil
		firestoreClient = nil

		t.Setenv("FEEDBACK_SINK", "slog")
		sink, kind, err := resolveFeedbackSink(nil)
		if err != nil || sink == nil || kind != "slog" {
			t.Fatalf("resolveFeedbackSink(slog) = (%v, %q, %v)", sink, kind, err)
		}

		t.Setenv("FEEDBACK_SINK", "firestore")
		if _, _, err := resolveFeedbackSink(nil); err == nil {
			t.Errorf("expected error when FEEDBACK_SINK=firestore with nil client")
		}

		t.Setenv("FEEDBACK_SINK", "webhook")
		t.Setenv("FEEDBACK_WEBHOOK_URL", "http://127.0.0.1:9999/hook")
		if _, _, err := resolveFeedbackSink(nil); err == nil {
			t.Errorf("expected error for insecure http:// webhook URL")
		}

		t.Setenv("FEEDBACK_SINK", "bogus")
		if _, _, err := resolveFeedbackSink(nil); err == nil {
			t.Errorf("expected error for unknown FEEDBACK_SINK")
		}

		rating := 4
		doc := firestoreFeedbackDoc(feedback.Entry{
			ID:            "fb-123",
			Timestamp:     time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC),
			Message:       "Love semantic search",
			Category:      "feature",
			ToolName:      "semantic_search_lexicon",
			Rating:        &rating,
			Subject:       "uid-1",
			ClientName:    "workbench",
			ServerVersion: eldamoServerVersion,
		}, "0.8.14")
		if doc["eldamo_version"] != "0.8.14" || doc["rating"] != 4 || doc["id"] != "fb-123" {
			t.Errorf("unexpected firestoreFeedbackDoc: %+v", doc)
		}
	})
}
