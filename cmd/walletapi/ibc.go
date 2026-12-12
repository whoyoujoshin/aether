package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/bech32"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"

	"github.com/whoyoujoshin/aether/wallet"
)

// Send to Osmosis: AETH leaves Aether over the transfer channel to
// Osmosis (docs/OSMOSIS-MAINNET.md) and arrives at an osmo1… address as
// AETH's ibc/… denom there, where any Osmosis wallet holds and trades it.
// Keplr and Leap can't sign for Aether (its account keys are ML-DSA-44),
// so this direction needs a wallet like this one; the way back is an
// ordinary Osmosis transaction to an aether1… address.

// mainnetOsmosisChannel is aether-1's transfer channel to osmosis-1,
// opened 2026-12-08 (docs/OSMOSIS-MAINNET.md): transfer/channel-0 on
// Aether, channel-111112 on Osmosis, where AETH is
// ibc/62C9E4AC…88E87. "" would hide the Osmosis send.
const mainnetOsmosisChannel = "channel-0"

// osmosisChannel is the channel in use: mainnet's unless
// --osmosis-channel gives one; "" means no Osmosis send.
var osmosisChannel string

// osmosisPrefix is the bech32 prefix a recipient must have: "osmo", or a
// devnet counterparty's (--osmosis-prefix).
var osmosisPrefix = "osmo"

const (
	// ibcSendGas is the gas limit an Osmosis send signs for (a bank send
	// uses ~160-215k; a transfer a little more), and with it the fee.
	ibcSendGas = 400_000
	// ibcSendTimeout is how long the packet may take to reach Osmosis
	// before it times out and the AETH comes back.
	ibcSendTimeout = 30 * time.Minute
)

// osmosisInfo is what GET /api/network says about the Osmosis path, nil
// when there is none.
func osmosisInfo() map[string]string {
	if osmosisChannel == "" {
		return nil
	}
	m := map[string]string{"channel": osmosisChannel, "chainId": osmoCfg.ChainID, "prefix": osmosisPrefix}
	// The channel's escrow account: AETH sent to Osmosis is held there,
	// and AETH coming home (or refunded) is paid out of it, so the window
	// names it "Osmosis" in the history rather than showing its address.
	if esc, err := bech32.ConvertAndEncode("aether", transfertypes.GetEscrowAddress(transfertypes.PortID, osmosisChannel)); err == nil {
		m["escrow"] = esc
	}
	osmosisPoolInfo(m)
	return m
}

// validOsmosisAddress accepts an osmo1… (osmosisPrefix) account address
// (20 bytes) or contract address (32 bytes).
func validOsmosisAddress(addr string) error {
	hrp, bz, err := bech32.DecodeAndConvert(addr)
	if err != nil {
		return fmt.Errorf("%q isn't an Osmosis address: %w", addr, err)
	}
	if hrp != osmosisPrefix {
		return fmt.Errorf("%q isn't an Osmosis address: it starts %s1, not %s1", addr, hrp, osmosisPrefix)
	}
	if len(bz) != 20 && len(bz) != 32 {
		return fmt.Errorf("%q isn't an Osmosis address: %d bytes", addr, len(bz))
	}
	return nil
}

type ibcSendRequest struct {
	From   string `json:"from"`
	To     string `json:"to"`     // osmo1…
	Amount string `json:"amount"` // uaeth, a plain integer string
}

// POST /api/ibc/send {"from","to","amount"} -> {"success", "tx_hash", "channel"}
// sends AETH to an Osmosis address over the Osmosis channel.
func handleIBCSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("use POST"))
		return
	}
	if osmosisChannel == "" {
		writeError(w, http.StatusConflict, fmt.Errorf("Aether has no transfer channel to Osmosis yet"))
		return
	}
	var req ibcSendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}
	if err := validOsmosisAddress(req.To); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	amount, err := parseUaeth(req.Amount)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	hash, code, rawLog, status, err := sendToOsmosis(r.Context(), req.From, req.To, amount)
	if err != nil {
		writeError(w, status, err)
		return
	}
	if code != 0 {
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "code": code, "message": rawLog})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "tx_hash": hash, "channel": osmosisChannel})
}

// sendToOsmosis signs and broadcasts an ICS-20 transfer of amount uaeth
// from the wallet's account fromName to the Osmosis address to. A
// broadcast the node refused comes back as code and rawLog with no error;
// status is the HTTP status for an error.
func sendToOsmosis(ctx context.Context, fromName, to string, amount sdkmath.Int) (hash string, code uint32, rawLog string, status int, err error) {
	wal, err := newWallet()
	if err != nil {
		return "", 0, "", http.StatusInternalServerError, err
	}
	from, err := wal.GetAccount(fromName)
	if err != nil {
		return "", 0, "", http.StatusNotFound, fmt.Errorf("sender account %q not found: %w", fromName, err)
	}
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		return "", 0, "", http.StatusInternalServerError, err
	}
	defer client.Close()
	num, seq, err := client.GetAccountInfo(from.Address)
	if err != nil {
		return "", 0, "", http.StatusBadGateway, fmt.Errorf("failed to fetch sender account info: %w", nodeError(err))
	}
	fees, err := client.Fee(ctx, wallet.AutoFees, ibcSendGas, wallet.BaseDenom)
	if err != nil {
		return "", 0, "", http.StatusBadGateway, err
	}
	msg := &transfertypes.MsgTransfer{
		SourcePort:       transfertypes.PortID,
		SourceChannel:    osmosisChannel,
		Token:            sdk.NewCoin(wallet.BaseDenom, amount),
		Sender:           from.Address,
		Receiver:         to,
		TimeoutTimestamp: uint64(time.Now().Add(ibcSendTimeout).UnixNano()),
	}
	signed, err := wal.BuildAndSignMsgTx(fromName, msg, wallet.TxParams{
		ChainID: chainID, AccountNumber: num, Sequence: seq, GasLimit: ibcSendGas, Fees: fees,
	})
	if err != nil {
		return "", 0, "", http.StatusInternalServerError, fmt.Errorf("failed to build/sign transaction: %w", err)
	}
	res, err := client.BroadcastTx(signed)
	if err != nil {
		return "", 0, "", http.StatusBadGateway, fmt.Errorf("failed to broadcast: %w", nodeError(err))
	}
	return res.TxHash, res.Code, res.RawLog, 0, nil
}

// GET /api/ibc/status?tx=<hash> -> what became of an Osmosis send:
// {"status": "pending"} until its transaction is in a block, then the
// packet's fate (wallet.PacketOutcome: in_flight, acked, failed,
// timed_out, settled), with "error" for a failed one.
func handleIBCStatus(w http.ResponseWriter, r *http.Request) {
	hash := r.URL.Query().Get("tx")
	if hash == "" || osmosisChannel == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("pass ?tx=<hash> of an Osmosis send"))
		return
	}
	client, err := wallet.NewClient(grpcEndpoint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	seq, err := client.SentPacketSequence(ctx, hash, osmosisChannel)
	if errors.Is(err, wallet.ErrTransactionNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, nodeError(err))
		return
	}
	out, err := client.SentPacketOutcome(ctx, transfertypes.PortID, osmosisChannel, seq)
	if err != nil {
		writeError(w, http.StatusBadGateway, nodeError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": out.Status, "sequence": seq, "error": out.Error, "settledBy": out.TxHash})
}
