package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strings"

	"cloud.google.com/go/firestore"
	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/mcpkit/feedback"
	"github.com/ghchinoy/mcpkit/telemetry"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	feedbackCollection = "mcp_feedback"

	eldamoFeedbackDescription = "Submit bug reports, missing or incorrect Eldamo entries, phonology/paradigm edge cases, feature requests, or UX feedback to the Candir / Mithlond maintainers. " +
		"Automatically records MCP client name and version, protocol version, server name and version, Eldamo dataset version, timestamp, and authenticated caller identity (sub/client_id) alongside your message."
)

// feedbackSinkOverride allows tests to inject a deterministic feedback.Sink
// without mutating environment variables or Firestore globals.
var feedbackSinkOverride feedback.Sink

// FirestoreFeedbackSink persists accepted feedback.Entry records into the
// configured Firestore database (mithlond-services / mcp_feedback).
type FirestoreFeedbackSink struct {
	client        *firestore.Client
	collection    string
	eldamoVersion string
	logger        *slog.Logger
}

// NewFirestoreFeedbackSink creates a feedback.Sink backed by Firestore.
func NewFirestoreFeedbackSink(client *firestore.Client, collection, eldamoVersion string, logger *slog.Logger) (*FirestoreFeedbackSink, error) {
	if client == nil {
		return nil, errors.New("firestore feedback sink requires non-nil Firestore client")
	}
	if strings.TrimSpace(collection) == "" {
		collection = feedbackCollection
	}
	return &FirestoreFeedbackSink{
		client:        client,
		collection:    collection,
		eldamoVersion: eldamoVersion,
		logger:        logger,
	}, nil
}

func firestoreFeedbackDoc(entry feedback.Entry, eldamoVersion string) map[string]any {
	doc := map[string]any{
		"id":               entry.ID,
		"timestamp":        entry.Timestamp.UTC(),
		"message":          entry.Message,
		"category":         entry.Category,
		"tool_name":        entry.ToolName,
		"client_name":      entry.ClientName,
		"client_version":   entry.ClientVersion,
		"protocol_version": entry.ProtocolVersion,
		"server_name":      entry.ServerName,
		"server_version":   entry.ServerVersion,
		"eldamo_version":   eldamoVersion,
		"subject":          entry.Subject,
		"client_id":        entry.ClientID,
	}
	if entry.Rating != nil {
		doc["rating"] = *entry.Rating
	}
	if len(entry.Context) > 0 {
		doc["context"] = entry.Context
	}
	return doc
}

// Write stores the normalized feedback entry in Firestore and emits a compact
// structured log event for Cloud Observability visibility.
func (s *FirestoreFeedbackSink) Write(ctx context.Context, entry feedback.Entry) error {
	doc := firestoreFeedbackDoc(entry, s.eldamoVersion)
	if _, err := s.client.Collection(s.collection).Doc(entry.ID).Set(ctx, doc); err != nil {
		return fmt.Errorf("storing feedback %s in Firestore collection %q: %w", entry.ID, s.collection, err)
	}
	telemetry.LoggerFromContext(ctx, s.logger).InfoContext(ctx, "mcp feedback stored",
		"event", "mcp_feedback_stored",
		"sink", "firestore",
		"collection", s.collection,
		"feedback_id", entry.ID,
		"category", entry.Category,
		"tool_name", entry.ToolName,
		"sub", entry.Subject,
		"client_id", entry.ClientID,
		"client_name", entry.ClientName,
		"eldamo_version", s.eldamoVersion,
	)
	return nil
}

// resolveFeedbackSink constructs the opt-in feedback.Sink requested by
// FEEDBACK_SINK. Returns (nil, "", nil) when feedback is disabled or unconfigured
// so the send_feedback tool self-hides on OSS/self-hosted deployments unless
// explicitly enabled.
func resolveFeedbackSink(fsClient *firestore.Client) (feedback.Sink, string, error) {
	if feedbackSinkOverride != nil {
		return feedbackSinkOverride, "override", nil
	}

	mode := strings.ToLower(strings.TrimSpace(os.Getenv("FEEDBACK_SINK")))
	switch mode {
	case "", "off", "disabled", "none":
		return nil, "", nil

	case "auto":
		if fsClient != nil {
			s, err := NewFirestoreFeedbackSink(fsClient, feedbackCollection, currentEldamoVersion(), slog.Default())
			return s, "firestore", err
		}
		if p := strings.TrimSpace(os.Getenv("FEEDBACK_FILE_PATH")); p != "" {
			s, err := feedback.NewJSONLSink(p)
			return s, "jsonl", err
		}
		if u := strings.TrimSpace(os.Getenv("FEEDBACK_WEBHOOK_URL")); u != "" {
			s, err := buildWebhookFeedbackSink(u)
			return s, "webhook", err
		}
		return nil, "", nil

	case "firestore":
		if fsClient == nil {
			return nil, "", errors.New("FEEDBACK_SINK=firestore requested, but Firestore client is not initialized (is AUTH_BYPASS=true?)")
		}
		s, err := NewFirestoreFeedbackSink(fsClient, feedbackCollection, currentEldamoVersion(), slog.Default())
		return s, "firestore", err

	case "jsonl":
		p := strings.TrimSpace(os.Getenv("FEEDBACK_FILE_PATH"))
		if p == "" {
			return nil, "", errors.New("FEEDBACK_SINK=jsonl requires FEEDBACK_FILE_PATH")
		}
		s, err := feedback.NewJSONLSink(p)
		return s, "jsonl", err

	case "slog", "log":
		return feedback.NewSlogSink(slog.Default()), "slog", nil

	case "webhook":
		u := strings.TrimSpace(os.Getenv("FEEDBACK_WEBHOOK_URL"))
		if u == "" {
			return nil, "", errors.New("FEEDBACK_SINK=webhook requires FEEDBACK_WEBHOOK_URL")
		}
		s, err := buildWebhookFeedbackSink(u)
		return s, "webhook", err

	default:
		return nil, "", fmt.Errorf("unknown FEEDBACK_SINK %q (expected firestore, jsonl, slog, webhook, auto, or off)", mode)
	}
}

func buildWebhookFeedbackSink(endpoint string) (*feedback.WebhookSink, error) {
	var opts []feedback.WebhookSinkOption
	if tok := strings.TrimSpace(os.Getenv("FEEDBACK_WEBHOOK_TOKEN")); tok != "" {
		opts = append(opts, feedback.WithWebhookHeader("Authorization", "Bearer "+tok))
	}
	return feedback.NewWebhookSink(endpoint, opts...)
}

func currentEldamoVersion() string {
	if m, err := data.GetManifest(); err == nil && m.EldamoVersion != "" {
		return m.EldamoVersion
	}
	return "unknown"
}

func eldamoFeedbackSubjectExtractor(ctx context.Context) (string, string) {
	if claims, ok := ClaimsFromContext(ctx); ok {
		sub, _ := claims["sub"].(string)
		clientID, _ := claims["client_id"].(string)
		if clientID == "" {
			if azp, ok := claims["azp"].(string); ok {
				clientID = azp
			}
		}
		return sub, clientID
	}
	if info := sdkauth.TokenInfoFromContext(ctx); info != nil {
		clientID, _ := info.Extra["client_id"].(string)
		return info.UserID, clientID
	}
	return "", ""
}

func eldamoFeedbackAuthorizer(ctx context.Context) error {
	claims, ok := ClaimsFromContext(ctx)
	if !ok || !authorizeScopes(claims, "lexicon:read") {
		return errors.New("submitting feedback requires an authenticated session with 'lexicon:read' scope")
	}
	return nil
}

func attachFeedbackTool(server *mcp.Server, icons []mcp.Icon) {
	sink, sinkKind, err := resolveFeedbackSink(firestoreClient)
	if err != nil {
		log.Printf("[MCP] Feedback tool disabled: %v", err)
		return
	}
	if sink == nil {
		return
	}

	if err := feedback.Attach(server, &feedback.Options{
		Sink:             sink,
		ToolDescription:  eldamoFeedbackDescription,
		ServerName:       "eldamo-mcp-server",
		ServerVersion:    eldamoServerVersion,
		Icons:            icons,
		SubjectExtractor: eldamoFeedbackSubjectExtractor,
		Authorizer:       eldamoFeedbackAuthorizer,
		Logger:           slog.Default(),
	}); err != nil {
		log.Printf("[MCP] Failed to attach send_feedback tool: %v", err)
		return
	}
	log.Printf("[MCP] Registered opt-in send_feedback tool (sink=%s)", sinkKind)
}
