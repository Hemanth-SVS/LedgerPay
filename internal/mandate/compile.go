package mandate

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Compile turns a constrained English policy into an envelope.
// This is deterministic on purpose: an LLM may draft text, but the ledger
// only trusts this parser + SQL checks. Never let a model write money.
var (
	rePerTx   = regexp.MustCompile(`(?i)(\d+)\s*(?:rs|rupees|inr)?\s*per\s*(?:tx|transaction|payment)`)
	reTotal   = regexp.MustCompile(`(?i)(?:total|cumulative|cap|budget)\s*(?:of)?\s*(\d+)`)
	rePayee   = regexp.MustCompile(`(?i)(?:account|payee|merchant)\s*(\d+)`)
	rePayer   = regexp.MustCompile(`(?i)payer\s*(?:account)?\s*(\d+)`)
	reConfirm = regexp.MustCompile(`(?i)confirm\s*(?:above|over|if over)\s*(\d+)`)
	reDays    = regexp.MustCompile(`(?i)(?:for|until)\s*(\d+)\s*days`)
)

type Draft struct {
	PayerAccountID       int64
	PerTxLimitPaise      int64
	CumulativeLimitPaise int64
	AllowedPayees        []int64
	ValidFrom            time.Time
	ValidUntil           time.Time
	ConfirmAbovePaise    *int64
	IntentText           string
}

func Compile(text string, now time.Time) (Draft, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Draft{}, fmt.Errorf("empty policy")
	}
	rupeesToPaise := func(s string) (int64, error) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, err
		}
		return n * 100, nil
	}

	d := Draft{
		IntentText: text,
		ValidFrom:  now,
		ValidUntil: now.Add(24 * time.Hour),
	}

	if m := rePerTx.FindStringSubmatch(text); m != nil {
		v, err := rupeesToPaise(m[1])
		if err != nil {
			return Draft{}, err
		}
		d.PerTxLimitPaise = v
	}
	if m := reTotal.FindStringSubmatch(text); m != nil {
		v, err := rupeesToPaise(m[1])
		if err != nil {
			return Draft{}, err
		}
		d.CumulativeLimitPaise = v
	}
	if m := rePayer.FindStringSubmatch(text); m != nil {
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return Draft{}, err
		}
		d.PayerAccountID = v
	}
	if m := reConfirm.FindStringSubmatch(text); m != nil {
		v, err := rupeesToPaise(m[1])
		if err != nil {
			return Draft{}, err
		}
		d.ConfirmAbovePaise = &v
	}
	if m := reDays.FindStringSubmatch(text); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return Draft{}, err
		}
		d.ValidUntil = now.Add(time.Duration(n) * 24 * time.Hour)
	}
	for _, m := range rePayee.FindAllStringSubmatch(text, -1) {
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return Draft{}, err
		}
		d.AllowedPayees = append(d.AllowedPayees, v)
	}
	if d.PayerAccountID == 0 {
		return Draft{}, fmt.Errorf("policy must name a payer account, e.g. 'payer 1'")
	}
	if d.PerTxLimitPaise == 0 {
		return Draft{}, fmt.Errorf("policy must name a per-transaction limit, e.g. '50 rupees per payment'")
	}
	if d.CumulativeLimitPaise == 0 {
		d.CumulativeLimitPaise = d.PerTxLimitPaise
	}
	if d.PerTxLimitPaise > d.CumulativeLimitPaise {
		return Draft{}, fmt.Errorf("per-tx limit cannot exceed cumulative cap")
	}
	if len(d.AllowedPayees) == 0 {
		return Draft{}, fmt.Errorf("policy must name at least one payee account")
	}
	return d, nil
}
