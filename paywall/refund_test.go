package paywall

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAssessReceipt_FailedCall(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	h.body, h.status = "broke", http.StatusBadGateway
	resp, body, hash := h.payMemo("/weather", "")
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
	raw := []byte(resp.Header.Get(HeaderReceipt))
	require.NotEmpty(t, raw)

	rep := AssessReceiptBytes(context.Background(), nil, raw)
	require.True(t, rep.Valid, rep.Problem)
	require.True(t, rep.FailedPaidCall)
	require.Equal(t, "server_error", rep.Failure)
	require.Equal(t, hash, rep.Payment)
	require.Equal(t, http.StatusBadGateway, rep.Status)
	require.Equal(t, h.payee.address, rep.PayTo)
	require.Equal(t, buyer(), rep.Payer)
	require.Equal(t, "10000", rep.Amount)
	require.NotEmpty(t, rep.ReceiptID)
	require.Contains(t, FormatReceiptReport(rep), "failedPaidCall: true")

	r, err := DecodeReceipt(string(raw))
	require.NoError(t, err)
	require.NoError(t, CheckReceipt(r, h.expect("/weather", hash, "", body, http.StatusBadGateway)))
}

func TestAssessReceipt_SuccessfulCall(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	resp, _, hash := h.payMemo("/forecast", `{"city":"oslo"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	rep := AssessReceiptBytes(context.Background(), nil, []byte(resp.Header.Get(HeaderReceipt)))
	require.True(t, rep.Valid, rep.Problem)
	require.False(t, rep.FailedPaidCall)
	require.Empty(t, rep.Failure)
	require.Equal(t, hash, rep.Payment)
	require.Equal(t, http.StatusOK, rep.Status)
	require.Contains(t, FormatReceiptReport(rep), "failedPaidCall: false")
}

func TestAssessReceipt_Tampered(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	h.body, h.status = "broke", http.StatusBadGateway
	resp, _, _ := h.payMemo("/weather", "")
	r, err := DecodeReceipt(resp.Header.Get(HeaderReceipt))
	require.NoError(t, err)

	tampered := *r
	tampered.Status = http.StatusOK // claim the failed call succeeded
	bz, err := json.Marshal(tampered)
	require.NoError(t, err)
	rep := AssessReceiptBytes(context.Background(), nil, bz)
	require.False(t, rep.Valid)
	require.False(t, rep.FailedPaidCall)
	require.Contains(t, rep.Problem, "bad signature")
	require.Equal(t, http.StatusOK, rep.Status, "the report still names the claimed status")

	forged := *r
	forged.Amount = "1"
	rep = AssessReceipt(context.Background(), nil, &forged)
	require.False(t, rep.Valid)
	require.Contains(t, rep.Problem, "bad signature")
}

func TestAssessReceipt_ClientErrorIsNotAFailedPaidCall(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	h.body, h.status = "nope", http.StatusBadRequest
	resp, _, _ := h.payMemo("/weather", "")
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	rep := AssessReceiptBytes(context.Background(), nil, []byte(resp.Header.Get(HeaderReceipt)))
	require.True(t, rep.Valid, rep.Problem)
	require.False(t, rep.FailedPaidCall)
	require.Equal(t, http.StatusBadRequest, rep.Status)
}

func TestParseReceipt_JSONAndHeader(t *testing.T) {
	h := newReceiptHarness(t, payeeSigns)
	resp, _, _ := h.payMemo("/forecast", "")
	header := resp.Header.Get(HeaderReceipt)
	fromHeader, err := ParseReceipt([]byte(header))
	require.NoError(t, err)
	bz, err := json.Marshal(fromHeader)
	require.NoError(t, err)
	fromJSON, err := ParseReceipt(bz)
	require.NoError(t, err)
	require.Equal(t, fromHeader.Signature, fromJSON.Signature)
	require.Equal(t, ReceiptID(*fromHeader), ReceiptID(*fromJSON))
	require.Equal(t, "refund:"+ReceiptID(*fromHeader)[:16], RefundMemo(*fromHeader))
}

func TestAssessReceipt_DelegatedFailedCall(t *testing.T) {
	receiptKey := newAgentKey(t)
	h := newReceiptHarness(t, func(payee agentKey) *ReceiptConfig {
		d, err := NewReceiptDelegation(payee.address, receiptKey.address, time.Now().Add(time.Hour).Unix(), payee.sign)
		require.NoError(t, err)
		return &ReceiptConfig{Sign: receiptKey.sign, Delegation: d}
	})
	h.status = http.StatusServiceUnavailable
	resp, _, _ := h.payMemo("/weather", "")
	rep := AssessReceiptBytes(context.Background(), nil, []byte(resp.Header.Get(HeaderReceipt)))
	require.True(t, rep.Valid, rep.Problem)
	require.True(t, rep.FailedPaidCall)
}
