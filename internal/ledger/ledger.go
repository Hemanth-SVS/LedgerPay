package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"time"

	"crypto/ed25519"

	"github.com/google/uuid"
	"github.com/heman/ledgerpay/internal/mandate"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrIdempotencyConflict = errors.New("idempotency key reused with a different body")
	ErrOverdraft           = errors.New("overdraft would be exceeded")
	ErrUnknownAccount      = errors.New("unknown account")
	ErrUnbalanced          = errors.New("journal lines do not sum to zero")
	ErrAmountOverflow      = errors.New("transfer amount exceeds the supported integer range")
	ErrBalanceOverflow     = errors.New("account balance exceeds the supported integer range")
	ErrMissingIdempotency  = errors.New("Idempotency-Key header is required")
	ErrBadMandate          = errors.New("invalid mandate_id")
)

type Line struct {
	AccountID int64 `json:"account_id"`
	Amount    int64 `json:"amount"` // signed paise; must sum to 0
}

type TransferRequest struct {
	Lines          []Line  `json:"lines"`
	MandateID      *string `json:"mandate_id,omitempty"`
	ConfirmationID *string `json:"confirmation_id,omitempty"`
}

type TransferResponse struct {
	TransferID string `json:"transfer_id"`
	Status     string `json:"status"`
	SpendPaise int64  `json:"spend_paise,omitempty"`
	MandateID  string `json:"mandate_id,omitempty"`
}

type Service struct {
	pool *pgxpool.Pool
	pub  ed25519.PublicKey
}

func New(pool *pgxpool.Pool, pub ed25519.PublicKey) *Service {
	return &Service{pool: pool, pub: pub}
}

func HashRequest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func (s *Service) Transfer(ctx context.Context, key string, body []byte) (status int, resp []byte, err error) {
	if key == "" {
		return 400, nil, ErrMissingIdempotency
	}

	var req TransferRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return 400, nil, fmt.Errorf("invalid json: %w", err)
	}
	if err := validate(req); err != nil {
		return 400, nil, err
	}

	hashReq := req
	hashReq.ConfirmationID = nil
	hash := HashRequest(CanonicalJSON(hashReq))

	var mandateID *uuid.UUID
	var confirmationID *uuid.UUID
	if req.MandateID != nil && *req.MandateID != "" {
		id, err := uuid.Parse(*req.MandateID)
		if err != nil {
			return 400, nil, ErrBadMandate
		}
		mandateID = &id
	}
	if req.ConfirmationID != nil && *req.ConfirmationID != "" {
		id, err := uuid.Parse(*req.ConfirmationID)
		if err != nil {
			return 400, nil, fmt.Errorf("invalid confirmation_id")
		}
		confirmationID = &id
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted,
	})
	if err != nil {
		return 500, nil, err
	}
	defer tx.Rollback(ctx)

	// Reserve the key in this transaction. A SELECT ... FOR UPDATE cannot lock
	// a row that does not exist, so concurrent first requests could both proceed.
	// The unique insert makes a competing request wait for this transaction to
	// commit or roll back before it decides whether it owns the key.
	tag, err := tx.Exec(ctx, `
		INSERT INTO idempotency_keys (key, request_hash, status_code, response_body)
		VALUES ($1, $2, 0, '{}'::jsonb)
		ON CONFLICT (key) DO NOTHING
	`, key, hash)
	if err != nil {
		return 500, nil, err
	}
	if tag.RowsAffected() == 0 {
		var existingHash string
		var existingStatus int
		var existingBody []byte
		err = tx.QueryRow(ctx, `
			SELECT request_hash, status_code, response_body
			FROM idempotency_keys
			WHERE key = $1
			FOR UPDATE
		`, key).Scan(&existingHash, &existingStatus, &existingBody)
		if err != nil {
			return 500, nil, err
		}
		if existingHash != hash {
			return 422, nil, ErrIdempotencyConflict
		}
		if existingStatus == 0 {
			return 500, nil, fmt.Errorf("idempotency record is incomplete")
		}
		if err := tx.Commit(ctx); err != nil {
			return 500, nil, err
		}
		return existingStatus, existingBody, nil
	}

	accountIDs := make([]int64, len(req.Lines))
	amounts := make([]int64, len(req.Lines))
	for i, l := range req.Lines {
		accountIDs[i] = l.AccountID
		amounts[i] = l.Amount
	}
	payer, payees, spend := mandate.SpendOf(accountIDs, amounts)

	if mandateID != nil {
		if err := validateMandateDebits(req.Lines, payer); err != nil {
			return 403, nil, err
		}
		// Lock the mandate before accounts so envelope checks are atomic
		// with the journal write (the property most agent-pay protocols skip).
		if err := mandate.Authorize(ctx, tx, s.pub, *mandateID, hash, confirmationID, spend, payer, payees, time.Now().UTC()); err != nil {
			return envelopeStatus(err), nil, err
		}
	}

	ids := uniqueSortedAccountIDs(req.Lines)
	// Lock accounts in id order to avoid deadlocks under concurrent transfers.
	rows, err := tx.Query(ctx, `
		SELECT id, cached_balance, overdraft_limit
		FROM accounts
		WHERE id = ANY($1)
		ORDER BY id
		FOR UPDATE
	`, ids)
	if err != nil {
		return 500, nil, err
	}
	type acct struct {
		id, bal, od int64
	}
	accts := make(map[int64]acct, len(ids))
	for rows.Next() {
		var a acct
		if err := rows.Scan(&a.id, &a.bal, &a.od); err != nil {
			rows.Close()
			return 500, nil, err
		}
		accts[a.id] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 500, nil, err
	}
	if len(accts) != len(ids) {
		return 400, nil, ErrUnknownAccount
	}

	type accountFlows struct {
		credits int64
		debits  int64
	}
	flows := make(map[int64]accountFlows, len(ids))
	for _, line := range req.Lines {
		flow := flows[line.AccountID]
		if line.Amount > 0 {
			flow.credits += line.Amount
		} else {
			flow.debits += -line.Amount
		}
		flows[line.AccountID] = flow
	}
	for id, flow := range flows {
		delta := flow.credits - flow.debits
		a := accts[id]
		next, ok := checkedAdd(a.bal, delta)
		if !ok {
			return 409, nil, ErrBalanceOverflow
		}
		if next < -a.od {
			return 409, nil, ErrOverdraft
		}
		a.bal = next
		accts[id] = a
	}

	transferID := uuid.New()
	if _, err := tx.Exec(ctx, `INSERT INTO transfers (id, status, mandate_id, spend_paise) VALUES ($1, 'committed', $2, $3)`, transferID, mandateID, spend); err != nil {
		return 500, nil, err
	}
	for _, line := range req.Lines {
		if _, err := tx.Exec(ctx, `
			INSERT INTO journal_lines (transfer_id, account_id, amount)
			VALUES ($1, $2, $3)
		`, transferID, line.AccountID, line.Amount); err != nil {
			return 500, nil, err
		}
	}
	for _, id := range ids {
		if _, err := tx.Exec(ctx, `UPDATE accounts SET cached_balance = $2 WHERE id = $1`, id, accts[id].bal); err != nil {
			return 500, nil, err
		}
	}

	eventID := uuid.New()
	payload, err := json.Marshal(map[string]any{
		"event":       "transfer.committed",
		"event_id":    eventID.String(),
		"transfer_id": transferID.String(),
		"lines":       req.Lines,
		"mandate_id":  mandateID,
		"spend_paise": spend,
	})
	if err != nil {
		return 500, nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO outbox (event_id, transfer_id, payload)
		VALUES ($1, $2, $3)
	`, eventID, transferID, payload); err != nil {
		return 500, nil, err
	}

	out := TransferResponse{TransferID: transferID.String(), Status: "committed", SpendPaise: spend}
	if mandateID != nil {
		out.MandateID = mandateID.String()
	}
	resp, err = json.Marshal(out)
	if err != nil {
		return 500, nil, err
	}
	tag, err = tx.Exec(ctx, `
		UPDATE idempotency_keys
		SET transfer_id = $2, status_code = 201, response_body = $3
		WHERE key = $1
	`, key, transferID, resp)
	if err != nil {
		return 500, nil, err
	}
	if tag.RowsAffected() != 1 {
		return 500, nil, fmt.Errorf("idempotency reservation was lost")
	}

	if err := tx.Commit(ctx); err != nil {
		return 500, nil, err
	}
	return 201, resp, nil
}

func validateMandateDebits(lines []Line, payer int64) error {
	for _, line := range lines {
		if line.Amount < 0 && line.AccountID != payer {
			return mandate.ErrWrongPayer
		}
	}
	return nil
}

func validate(req TransferRequest) error {
	if len(req.Lines) < 2 {
		return fmt.Errorf("at least two journal lines are required")
	}
	var totalDebits, totalCredits int64
	for _, l := range req.Lines {
		if l.Amount == 0 {
			return fmt.Errorf("line amount cannot be zero")
		}
		if l.Amount < 0 {
			if l.Amount == -1<<63 {
				return ErrAmountOverflow
			}
			var ok bool
			totalDebits, ok = checkedAdd(totalDebits, -l.Amount)
			if !ok {
				return ErrAmountOverflow
			}
		} else {
			var ok bool
			totalCredits, ok = checkedAdd(totalCredits, l.Amount)
			if !ok {
				return ErrAmountOverflow
			}
		}
	}
	if totalDebits != totalCredits {
		return ErrUnbalanced
	}
	return nil
}

func checkedAdd(a, b int64) (int64, bool) {
	sum := a + b
	if (b > 0 && sum < a) || (b < 0 && sum > a) {
		return 0, false
	}
	return sum, true
}

func uniqueSortedAccountIDs(lines []Line) []int64 {
	seen := map[int64]struct{}{}
	for _, l := range lines {
		seen[l.AccountID] = struct{}{}
	}
	ids := make([]int64, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func CanonicalJSON(req TransferRequest) []byte {
	b, _ := json.Marshal(req)
	return b
}

func (s *Service) Health(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

type Account struct {
	ID             int64 `json:"id"`
	BalancePaise   int64 `json:"balance_paise"`
	OverdraftPaise int64 `json:"overdraft_paise"`
}

type Summary struct {
	Accounts          int64 `json:"accounts"`
	CustomerPaise     int64 `json:"customer_paise"`
	ConservationPaise int64 `json:"conservation_paise"`
	DriftPaise        int64 `json:"drift_paise"`
	Transfers         int64 `json:"transfers"`
	OutboxPending     int64 `json:"outbox_pending"`
	InboxEvents       int64 `json:"inbox_events"`
	DeadLetters       int64 `json:"dead_letters"`
}

type TransferStatus struct {
	TransferID      uuid.UUID `json:"transfer_id"`
	Status          string    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	OutboxEvents    int64     `json:"outbox_events"`
	PublishedEvents int64     `json:"published_events"`
	ConsumedEvents  int64     `json:"consumed_events"`
	JournalSumPaise int64     `json:"journal_sum_paise"`
}

type TransferListItem struct {
	TransferID string    `json:"transfer_id"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

type TransferList struct {
	Items []TransferListItem `json:"items"`
}

type JournalLine struct {
	ID          string `json:"id"`
	AccountID   string `json:"account_id"`
	AmountPaise string `json:"amount_paise"`
}

type JournalPage struct {
	Items       []JournalLine `json:"items"`
	NextAfterID string        `json:"next_after_id,omitempty"`
}

func (s *Service) Account(ctx context.Context, id int64) (Account, error) {
	var a Account
	err := s.pool.QueryRow(ctx, `SELECT id, cached_balance, overdraft_limit FROM accounts WHERE id = $1`, id).
		Scan(&a.ID, &a.BalancePaise, &a.OverdraftPaise)
	return a, err
}

func (s *Service) Summary(ctx context.Context) (Summary, error) {
	var sum Summary
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM accounts),
			(SELECT COALESCE(SUM(cached_balance), 0) FROM accounts WHERE id <> 0),
			(SELECT COALESCE(SUM(cached_balance), 0) FROM accounts),
			(SELECT COALESCE(SUM(ABS(a.cached_balance - COALESCE(j.journal_balance, 0))), 0)
			 FROM accounts a
			 LEFT JOIN (
			   SELECT account_id, SUM(amount) AS journal_balance
			   FROM journal_lines GROUP BY account_id
			 ) j ON j.account_id = a.id),
			(SELECT count(*) FROM transfers),
			(SELECT count(*) FROM outbox WHERE published_at IS NULL),
			(SELECT count(*) FROM consumer_inbox),
			(SELECT count(*) FROM consumer_dead_letters)
	`).Scan(&sum.Accounts, &sum.CustomerPaise, &sum.ConservationPaise, &sum.DriftPaise, &sum.Transfers,
		&sum.OutboxPending, &sum.InboxEvents, &sum.DeadLetters)
	return sum, err
}

func (s *Service) TransferStatus(ctx context.Context, id uuid.UUID) (TransferStatus, error) {
	var status TransferStatus
	err := s.pool.QueryRow(ctx, `
		SELECT t.id, t.status, t.created_at,
			(SELECT count(*) FROM outbox o WHERE o.transfer_id = t.id),
			(SELECT count(*) FROM outbox o WHERE o.transfer_id = t.id AND o.published_at IS NOT NULL),
			(SELECT count(*) FROM consumer_inbox i WHERE i.transfer_id = t.id),
			(SELECT COALESCE(sum(j.amount), 0) FROM journal_lines j WHERE j.transfer_id = t.id)
		FROM transfers t
		WHERE t.id = $1
	`, id).Scan(&status.TransferID, &status.Status, &status.CreatedAt,
		&status.OutboxEvents, &status.PublishedEvents, &status.ConsumedEvents, &status.JournalSumPaise)
	return status, err
}

func (s *Service) RecentTransfers(ctx context.Context, limit int) (TransferList, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, status, created_at
		FROM transfers
		ORDER BY created_at DESC, id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return TransferList{}, err
	}
	defer rows.Close()

	result := TransferList{Items: make([]TransferListItem, 0)}
	for rows.Next() {
		var item TransferListItem
		if err := rows.Scan(&item.TransferID, &item.Status, &item.CreatedAt); err != nil {
			return TransferList{}, err
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return TransferList{}, err
	}
	return result, nil
}

func (s *Service) JournalLines(ctx context.Context, transferID uuid.UUID, limit int, afterID int64) (JournalPage, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM transfers WHERE id = $1)`, transferID).Scan(&exists); err != nil {
		return JournalPage{}, err
	}
	if !exists {
		return JournalPage{}, pgx.ErrNoRows
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, amount
		FROM journal_lines
		WHERE transfer_id = $1 AND id > $2
		ORDER BY id
		LIMIT $3
	`, transferID, afterID, limit+1)
	if err != nil {
		return JournalPage{}, err
	}
	defer rows.Close()

	result := JournalPage{Items: make([]JournalLine, 0, limit)}
	for rows.Next() {
		var id, accountID, amount int64
		if err := rows.Scan(&id, &accountID, &amount); err != nil {
			return JournalPage{}, err
		}
		if len(result.Items) == limit {
			result.NextAfterID = result.Items[len(result.Items)-1].ID
			break
		}
		result.Items = append(result.Items, JournalLine{
			ID: strconv.FormatInt(id, 10), AccountID: strconv.FormatInt(accountID, 10),
			AmountPaise: strconv.FormatInt(amount, 10),
		})
	}
	if err := rows.Err(); err != nil {
		return JournalPage{}, err
	}
	return result, nil
}

func envelopeStatus(err error) int {
	switch {
	case errors.Is(err, mandate.ErrBadSignature), errors.Is(err, mandate.ErrStepUpRequired):
		return 403
	case errors.Is(err, mandate.ErrPerTxLimit),
		errors.Is(err, mandate.ErrCumulativeLimit),
		errors.Is(err, mandate.ErrPayeeNotAllowed),
		errors.Is(err, mandate.ErrWrongPayer),
		errors.Is(err, mandate.ErrExpired),
		errors.Is(err, mandate.ErrInactive):
		return 403
	default:
		return 400
	}
}
