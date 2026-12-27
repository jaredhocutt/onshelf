package api

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
)

// audit emits only explicitly selected, non-secret security event fields.
func (s *Server) audit(r *http.Request, event, outcome, target string, extra ...any) {
	logger := s.cfg.AuditLogger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	attrs := []any{"event", event, "outcome", outcome, "client_ip", clientAddr(r, s.cfg.TrustedProxies)}
	if u := currentUser(r); u != nil {
		attrs = append(attrs, "actor_id", u.ID, "actor_role", u.Role)
	}
	if target != "" {
		attrs = append(attrs, "target_id", target)
	}
	attrs = append(attrs, extra...)
	logger.InfoContext(r.Context(), "audit", attrs...)
}

func accountFingerprint(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return fmt.Sprintf("%x", sum[:8])
}
