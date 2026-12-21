package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type contextKey string

const actorContextKey contextKey = "ledgerpay_actor"

// AuthConfig enforces API key authentication via LEDGERPAY_API_KEYS and/or Postgres api_keys.
// Format for LEDGERPAY_API_KEYS: "secret1:admin,secret2:agent" (role defaults to "admin").
type AuthConfig struct {
	Keys map[string]string
	Pool *pgxpool.Pool
}

func AuthConfigFromEnv(pool *pgxpool.Pool) *AuthConfig {
	raw := strings.TrimSpace(os.Getenv("LEDGERPAY_API_KEYS"))
	keys := make(map[string]string)
	if raw != "" {
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			parts := strings.SplitN(entry, ":", 2)
			secret := strings.TrimSpace(parts[0])
			role := "admin"
			if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
				role = strings.TrimSpace(parts[1])
			}
			if secret != "" {
				keys[secret] = role
			}
		}
	}
	if len(keys) == 0 && os.Getenv("AUTH_REQUIRED") != "true" {
		return nil
	}
	return &AuthConfig{Keys: keys, Pool: pool}
}

func HashAPIKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func GenerateAPIKey() (plaintext, prefix, hash string, err error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", "", err
	}
	plaintext = "lp_live_" + hex.EncodeToString(b[:])
	prefix = plaintext[:16]
	return plaintext, prefix, HashAPIKey(plaintext), nil
}

func (a *AuthConfig) CreateDBKey(ctx context.Context, role string, principalID *int64) (id uuid.UUID, plaintext, prefix string, err error) {
	id = uuid.New()
	plaintext, prefix, hash, err := GenerateAPIKey()
	if err != nil {
		return uuid.Nil, "", "", err
	}
	_, err = a.Pool.Exec(ctx, `
		INSERT INTO api_keys (id, key_prefix, key_hash, role, principal_id)
		VALUES ($1, $2, $3, $4, $5)
	`, id, prefix, hash, role, principalID)
	if err != nil {
		return uuid.Nil, "", "", err
	}
	return id, plaintext, prefix, nil
}

func (a *AuthConfig) Authenticate(r *http.Request) (role string, ok bool) {
	if a == nil || (len(a.Keys) == 0 && a.Pool == nil) {
		return "anonymous", true
	}
	token := strings.TrimSpace(r.Header.Get("X-API-Key"))
	if token == "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			token = strings.TrimSpace(auth[7:])
		}
	}
	if token == "" {
		return "", false
	}
	for k, rRole := range a.Keys {
		if len(token) == len(k) && subtle.ConstantTimeCompare([]byte(token), []byte(k)) == 1 {
			return rRole, true
		}
	}
	if a.Pool != nil {
		var dbRole string
		err := a.Pool.QueryRow(r.Context(), `
			SELECT role FROM api_keys
			WHERE key_hash = $1 AND revoked_at IS NULL
		`, HashAPIKey(token)).Scan(&dbRole)
		if err == nil && dbRole != "" {
			return dbRole, true
		}
	}
	return "", false
}

func ActorFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(actorContextKey).(string); ok && v != "" {
		return v
	}
	return "anonymous"
}

func withAuth(cfg *AuthConfig, next http.Handler) http.Handler {
	if cfg == nil || (len(cfg.Keys) == 0 && cfg.Pool == nil) {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublicPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		role, ok := cfg.Authenticate(r)
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", `Bearer realm="ledgerpay"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"missing or invalid API key"}`))
			return
		}
		ctx := context.WithValue(r.Context(), actorContextKey, role)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isPublicPath(path string) bool {
	return path == "/" || path == "/healthz" || path == "/metrics" ||
		path == "/v1/webhooks/payin" || strings.HasPrefix(path, "/assets/")
}
