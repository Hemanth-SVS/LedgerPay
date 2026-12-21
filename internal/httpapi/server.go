package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/heman/ledgerpay/internal/audit"
	"github.com/heman/ledgerpay/internal/cache"
	"github.com/heman/ledgerpay/internal/ledger"
	"github.com/heman/ledgerpay/internal/mandate"
	"github.com/heman/ledgerpay/internal/obs"
	"github.com/heman/ledgerpay/internal/rails"
	"github.com/jackc/pgx/v5"
)

const summaryCacheKey = "ledgerpay:summary:v1"

type Server struct {
	Ledger        *ledger.Service
	Mandates      *mandate.Store
	Audit         *audit.Store
	Cache         *cache.Redis
	Metrics       *obs.Metrics
	Auth          *AuthConfig
	WebhookSecret string
	Name          string
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.home)
	mux.Handle("GET /assets/", s.assets())
	mux.HandleFunc("GET /healthz", s.health)
	if s.Metrics != nil {
		mux.Handle("GET /metrics", s.Metrics.Handler())
	}
	mux.HandleFunc("GET /v1/summary", s.summary)
	mux.HandleFunc("GET /v1/accounts/{id}", s.account)
	mux.HandleFunc("GET /v1/transfers/{id}", s.transferStatus)
	mux.HandleFunc("GET /v1/transfers", s.recentTransfers)
	mux.HandleFunc("GET /v1/transfers/{id}/lines", s.journalLines)
	mux.HandleFunc("GET /v1/mandates", s.listMandates)
	mux.HandleFunc("GET /v1/audit-logs", s.listAuditLogs)
	mux.HandleFunc("POST /transfers", s.transfers)
	mux.HandleFunc("POST /v1/principals", s.createPrincipal)
	mux.HandleFunc("POST /v1/mandates/compile", s.compileMandate)
	mux.HandleFunc("POST /v1/mandates", s.createMandate)
	mux.HandleFunc("POST /v1/mandates/{id}/confirm", s.confirmMandate)
	mux.HandleFunc("POST /v1/mandates/{id}/revoke", s.revokeMandate)
	mux.HandleFunc("GET /v1/mandates/{id}", s.getMandate)
	mux.HandleFunc("GET /v1/metered/search", s.meteredQuote)
	mux.HandleFunc("POST /v1/metered/search", s.meteredSearch)
	mux.HandleFunc("POST /v1/api-keys", s.createAPIKey)
	mux.HandleFunc("POST /v1/webhooks/payin", s.payinWebhook)
	return obs.Middleware(s.Name, s.Metrics, withAuth(s.Auth, mux))
}

func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	if s.Cache != nil {
		if cached, hit, err := s.Cache.Get(r.Context(), summaryCacheKey); err == nil && hit {
			s.Metrics.IncCacheHit()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Cache", "HIT")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(cached))
			return
		}
		s.Metrics.IncCacheMiss()
	}
	sum, err := s.Ledger.Summary(r.Context())
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if s.Cache != nil {
		if raw, err := json.Marshal(sum); err == nil {
			_ = s.Cache.SetEX(r.Context(), summaryCacheKey, 2*time.Second, string(raw))
		}
	}
	w.Header().Set("X-Cache", "MISS")
	writeJSON(w, 200, sum)
}

func (s *Server) account(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, fmt.Errorf("bad account id"))
		return
	}
	a, err := s.Ledger.Account(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, 404, err)
		} else {
			writeErr(w, 500, err)
		}
		return
	}
	writeJSON(w, 200, a)
}

func (s *Server) transferStatus(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, fmt.Errorf("bad transfer id"))
		return
	}
	status, err := s.Ledger.TransferStatus(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, 404, err)
		} else {
			writeErr(w, 500, err)
		}
		return
	}
	writeJSON(w, 200, status)
}

func (s *Server) recentTransfers(w http.ResponseWriter, r *http.Request) {
	limit, err := queryLimit(r, 20)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	list, err := s.Ledger.RecentTransfers(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) journalLines(w http.ResponseWriter, r *http.Request) {
	transferID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("bad transfer id"))
		return
	}
	limit, err := queryLimit(r, 20)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	afterID := int64(0)
	if values, exists := r.URL.Query()["after_id"]; exists {
		if len(values) != 1 || values[0] == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("after_id must be a positive integer"))
			return
		}
		afterID, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || afterID <= 0 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("after_id must be a positive integer"))
			return
		}
	}
	page, err := s.Ledger.JournalLines(r.Context(), transferID, limit, afterID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, err)
		} else {
			writeErr(w, http.StatusInternalServerError, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func queryLimit(r *http.Request, fallback int) (int, error) {
	values, exists := r.URL.Query()["limit"]
	if !exists {
		return fallback, nil
	}
	if len(values) != 1 || values[0] == "" {
		return 0, fmt.Errorf("limit must be between 1 and 50")
	}
	limit, err := strconv.Atoi(values[0])
	if err != nil || limit < 1 || limit > 50 {
		return 0, fmt.Errorf("limit must be between 1 and 50")
	}
	return limit, nil
}

func (s *Server) listMandates(w http.ResponseWriter, r *http.Request) {
	list, err := s.Mandates.List(r.Context(), 20)
	if err != nil {
		writeErr(w, 500, err)
		return
	}
	if list == nil {
		list = []mandate.Mandate{}
	}
	writeJSON(w, 200, list)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.Ledger.Health(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *Server) transfers(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "could not read body", http.StatusBadRequest)
		return
	}
	status, resp, err := s.Ledger.Transfer(r.Context(), key, body)
	if err != nil {
		writeErr(w, status, err)
		return
	}
	if s.Cache != nil && status >= 200 && status < 300 {
		_ = s.Cache.Del(r.Context(), summaryCacheKey)
	}
	s.Audit.Record(r.Context(), ActorFromContext(r.Context()), "transfer.commit", "transfer", key, r.Header.Get("X-Request-ID"), map[string]any{"status": status})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(resp)
}

func (s *Server) createPrincipal(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	p, err := s.Mandates.CreatePrincipal(r.Context(), in.Kind, in.Name)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, p)
}

func (s *Server) compileMandate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text        string `json:"text"`
		PrincipalID int64  `json:"principal_id"`
		Kind        string `json:"kind"`
		Materialize bool   `json:"materialize"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	if in.Kind == "" {
		in.Kind = "intent"
	}
	draft, err := mandate.Compile(in.Text, time.Now().UTC())
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if !in.Materialize {
		writeJSON(w, 200, draft)
		return
	}
	m, err := s.Mandates.CreateMandate(r.Context(), in.PrincipalID, nil, in.Kind, draft)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, m)
}

func (s *Server) createMandate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PrincipalID          int64   `json:"principal_id"`
		Kind                 string  `json:"kind"`
		PayerAccountID       int64   `json:"payer_account_id"`
		PerTxLimitPaise      int64   `json:"per_tx_limit_paise"`
		CumulativeLimitPaise int64   `json:"cumulative_limit_paise"`
		AllowedPayees        []int64 `json:"allowed_payees"`
		ValidHours           int     `json:"valid_hours"`
		ConfirmAbovePaise    *int64  `json:"confirm_above_paise"`
		IntentText           string  `json:"intent_text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	if in.Kind == "" {
		in.Kind = "intent"
	}
	if in.ValidHours <= 0 {
		in.ValidHours = 24
	}
	now := time.Now().UTC()
	m, err := s.Mandates.CreateMandate(r.Context(), in.PrincipalID, nil, in.Kind, mandate.Draft{
		PayerAccountID:       in.PayerAccountID,
		PerTxLimitPaise:      in.PerTxLimitPaise,
		CumulativeLimitPaise: in.CumulativeLimitPaise,
		AllowedPayees:        in.AllowedPayees,
		ValidFrom:            now,
		ValidUntil:           now.Add(time.Duration(in.ValidHours) * time.Hour),
		ConfirmAbovePaise:    in.ConfirmAbovePaise,
		IntentText:           in.IntentText,
	})
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, m)
}

func (s *Server) getMandate(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	m, err := s.Mandates.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, 404, err)
		} else {
			writeErr(w, 500, err)
		}
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) confirmMandate(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	var req ledger.TransferRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, 400, err)
		return
	}
	hash := ledger.HashRequest(ledger.CanonicalJSON(req))
	cid, err := s.Mandates.Confirm(r.Context(), id, hash)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	writeJSON(w, 201, map[string]string{"confirmation_id": cid.String(), "request_hash": hash})
}

func (s *Server) revokeMandate(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	if err := s.Mandates.Revoke(r.Context(), id); err != nil {
		writeErr(w, 400, err)
		return
	}
	s.Audit.Record(r.Context(), ActorFromContext(r.Context()), "mandate.revoke", "mandate", id.String(), r.Header.Get("X-Request-ID"), nil)
	writeJSON(w, 200, map[string]string{"status": "revoked"})
}

func (s *Server) listAuditLogs(w http.ResponseWriter, r *http.Request) {
	entries, err := s.Audit.List(r.Context(), 50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": entries})
}

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil || s.Auth.Pool == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("database-backed api keys require AUTH_REQUIRED=true or DB pool"))
		return
	}
	var in struct {
		Role        string `json:"role"`
		PrincipalID *int64 `json:"principal_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.Role == "" {
		in.Role = "agent"
	}
	id, plaintext, prefix, err := s.Auth.CreateDBKey(r.Context(), in.Role, in.PrincipalID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Audit.Record(r.Context(), ActorFromContext(r.Context()), "api_key.create", "api_key", id.String(), r.Header.Get("X-Request-ID"), map[string]any{"role": in.Role, "prefix": prefix})
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id.String(),
		"key_prefix": prefix,
		"api_key":    plaintext,
		"role":       in.Role,
	})
}

func (s *Server) payinWebhook(w http.ResponseWriter, r *http.Request) {
	if s.WebhookSecret == "" {
		writeErr(w, http.StatusServiceUnavailable, rails.ErrWebhookDisabled)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !rails.VerifyWebhookSignature(s.WebhookSecret, body, r.Header.Get("X-Webhook-Signature")) {
		writeErr(w, http.StatusUnauthorized, rails.ErrInvalidSignature)
		return
	}
	var ev rails.PayInEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if ev.EventID == "" || ev.Provider == "" || ev.AccountID <= 0 || ev.AmountPaise <= 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid payin webhook payload"))
		return
	}
	transferBody, _ := json.Marshal(ledger.TransferRequest{
		Lines: []ledger.Line{
			{AccountID: 0, Amount: -ev.AmountPaise},
			{AccountID: ev.AccountID, Amount: ev.AmountPaise},
		},
	})
	idemKey := "webhook:" + ev.Provider + ":" + ev.EventID
	status, resp, err := s.Ledger.Transfer(r.Context(), idemKey, transferBody)
	if err != nil {
		writeErr(w, status, err)
		return
	}
	if s.Cache != nil && status >= 200 && status < 300 {
		_ = s.Cache.Del(r.Context(), summaryCacheKey)
	}
	s.Audit.Record(r.Context(), "webhook:"+ev.Provider, "payin.settled", "account", strconv.FormatInt(ev.AccountID, 10), r.Header.Get("X-Request-ID"), map[string]any{"event_id": ev.EventID, "amount_paise": ev.AmountPaise})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(resp)
}

const meteredPricePaise int64 = 100
const meteredPayee int64 = 10000

func (s *Server) meteredQuote(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusPaymentRequired)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"x402Version": 1,
		"error":       "payment required",
		"accepts": []map[string]any{{
			"scheme":        "ledgerpay.mandate",
			"network":       "ledgerpay",
			"resource":      "/v1/metered/search",
			"payee_account": meteredPayee,
			"amount_paise":  meteredPricePaise,
			"description":   "one search over the ledger-backed tool",
		}},
	})
}

func (s *Server) meteredSearch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MandateID      string `json:"mandate_id"`
		PayerAccountID int64  `json:"payer_account_id"`
		Query          string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	if in.MandateID == "" {
		s.meteredQuote(w, r)
		return
	}
	body, _ := json.Marshal(ledger.TransferRequest{
		Lines: []ledger.Line{
			{AccountID: in.PayerAccountID, Amount: -meteredPricePaise},
			{AccountID: meteredPayee, Amount: meteredPricePaise},
		},
		MandateID: &in.MandateID,
	})
	key := r.Header.Get("Idempotency-Key")
	status, resp, err := s.Ledger.Transfer(r.Context(), key, body)
	if err != nil {
		writeErr(w, status, err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"results": []string{
			"LedgerPay: ACID journal with agent mandates",
			"Query: " + in.Query,
		},
		"settlement": json.RawMessage(resp),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	if code == 0 {
		code = http.StatusInternalServerError
	}
	switch {
	case errors.Is(err, ledger.ErrIdempotencyConflict):
		code = http.StatusUnprocessableEntity
	case errors.Is(err, ledger.ErrOverdraft):
		code = http.StatusConflict
	case errors.Is(err, ledger.ErrMissingIdempotency):
		code = http.StatusBadRequest
	case errors.Is(err, mandate.ErrBadSignature),
		errors.Is(err, mandate.ErrStepUpRequired),
		errors.Is(err, mandate.ErrPerTxLimit),
		errors.Is(err, mandate.ErrCumulativeLimit),
		errors.Is(err, mandate.ErrPayeeNotAllowed),
		errors.Is(err, mandate.ErrWrongPayer),
		errors.Is(err, mandate.ErrExpired),
		errors.Is(err, mandate.ErrInactive):
		if code < 400 {
			code = http.StatusForbidden
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
