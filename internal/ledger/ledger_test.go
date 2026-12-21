package ledger

import (
	"errors"
	"testing"

	"github.com/heman/ledgerpay/internal/mandate"
)

func TestValidateRequiresBalancedLines(t *testing.T) {
	err := validate(TransferRequest{Lines: []Line{
		{AccountID: 1, Amount: -100},
		{AccountID: 2, Amount: 50},
	}})
	if err != ErrUnbalanced {
		t.Fatalf("got %v, want ErrUnbalanced", err)
	}
}

func TestMandateRejectsDebitFromDifferentAccount(t *testing.T) {
	err := validateMandateDebits([]Line{
		{AccountID: 10, Amount: -40},
		{AccountID: 11, Amount: -60},
		{AccountID: 20, Amount: 100},
	}, 10)
	if !errors.Is(err, mandate.ErrWrongPayer) {
		t.Fatalf("got %v, want ErrWrongPayer", err)
	}
}

func TestMandateAllowsMultipleDebitsFromAuthorizedPayer(t *testing.T) {
	err := validateMandateDebits([]Line{
		{AccountID: 10, Amount: -40},
		{AccountID: 10, Amount: -60},
		{AccountID: 20, Amount: 100},
	}, 10)
	if err != nil {
		t.Fatalf("got %v, want nil", err)
	}
}

func TestValidateAcceptsDoubleEntry(t *testing.T) {
	err := validate(TransferRequest{Lines: []Line{
		{AccountID: 1, Amount: -250},
		{AccountID: 2, Amount: 250},
	}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsAmountOverflow(t *testing.T) {
	err := validate(TransferRequest{Lines: []Line{
		{AccountID: 1, Amount: 1<<63 - 1},
		{AccountID: 2, Amount: 1},
		{AccountID: 3, Amount: -1 << 63},
	}})
	if !errors.Is(err, ErrAmountOverflow) {
		t.Fatalf("got %v, want ErrAmountOverflow", err)
	}

	err = validate(TransferRequest{Lines: []Line{
		{AccountID: 1, Amount: -1 << 63},
		{AccountID: 2, Amount: 1<<63 - 1},
		{AccountID: 3, Amount: 1},
	}})
	if !errors.Is(err, ErrAmountOverflow) {
		t.Fatalf("got %v, want ErrAmountOverflow for MinInt64", err)
	}
}

func TestCheckedAddRejectsOverflow(t *testing.T) {
	if _, ok := checkedAdd(1<<63-1, 1); ok {
		t.Fatal("positive overflow was accepted")
	}
	if _, ok := checkedAdd(-1<<63, -1); ok {
		t.Fatal("negative overflow was accepted")
	}
	if got, ok := checkedAdd(1<<63-1, -(1<<63 - 1)); !ok || got != 0 {
		t.Fatalf("safe boundary addition returned (%d, %t)", got, ok)
	}
}

func TestHashIsStable(t *testing.T) {
	a := HashRequest([]byte(`{"lines":[{"account_id":1,"amount":-1},{"account_id":2,"amount":1}]}`))
	b := HashRequest([]byte(`{"lines":[{"account_id":1,"amount":-1},{"account_id":2,"amount":1}]}`))
	if a != b || a == "" {
		t.Fatalf("unstable hash %s %s", a, b)
	}
}
