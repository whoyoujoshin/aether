package arena

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/whoyoujoshin/aether/notary"
)

// HashRuling is the lowercase hex sha256 of rulingJson's UTF-8 bytes.
func HashRuling(rulingJSON string) string {
	sum := sha256.Sum256([]byte(rulingJSON))
	return hex.EncodeToString(sum[:])
}

// MemoFor is the settlement memo: arbiter:v1:<jobId>:<rulingSha256>.
func MemoFor(jobID, hash string) string {
	return MemoPrefix + jobID + ":" + hash
}

// ParseMemo reads an Arbiter settlement memo.
func ParseMemo(memo string) (jobID, hash string, err error) {
	rest, ok := strings.CutPrefix(memo, MemoPrefix)
	if !ok {
		return "", "", fmt.Errorf("not an arbiter memo")
	}
	jobID, hash, ok = strings.Cut(rest, ":")
	if !ok || !jobsValidID(jobID) || len(hash) != 64 {
		return "", "", fmt.Errorf("an arbiter memo is arbiter:v1:<jobId>:<sha256>")
	}
	return jobID, hash, nil
}

func jobsValidID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// VerifyRuling checks sha256(rulingJson) == rulingSha256, that the
// expected memo is arbiter:v1:<jobId>:<hash>, and that tx (when given)
// succeeded and carries that memo.
func VerifyRuling(req RulingVerifyRequest, tx *Tx) RulingVerifyResult {
	out := RulingVerifyResult{
		TxHash: req.TxHash,
		JobID:  req.JobID,
	}
	if strings.TrimSpace(req.RulingJSON) == "" {
		out.Problems = append(out.Problems, "rulingJson is empty")
		return out
	}
	out.ComputedSHA256 = HashRuling(req.RulingJSON)
	want := strings.ToLower(strings.TrimSpace(req.RulingSHA256))
	out.HashMatch = want != "" && out.ComputedSHA256 == want
	if !out.HashMatch {
		out.Problems = append(out.Problems, "sha256(rulingJson) does not equal rulingSha256")
	}

	var doc RulingDoc
	if err := json.Unmarshal([]byte(req.RulingJSON), &doc); err != nil {
		out.Problems = append(out.Problems, "rulingJson is not arbiter:v1 JSON: "+err.Error())
	} else {
		if doc.Version != "" && doc.Version != RulingVersion {
			out.Problems = append(out.Problems, "ruling version is "+doc.Version+", not "+RulingVersion)
		}
		if out.JobID == "" {
			out.JobID = doc.JobID
		} else if doc.JobID != "" && doc.JobID != out.JobID {
			out.Problems = append(out.Problems, "rulingJson names job "+doc.JobID+", not "+out.JobID)
		}
	}

	if out.JobID == "" {
		out.Problems = append(out.Problems, "no job id")
	}
	out.ExpectedMemo = MemoFor(out.JobID, out.ComputedSHA256)
	claimedMemo := strings.TrimSpace(req.Memo)
	if claimedMemo == "" {
		claimedMemo = out.ExpectedMemo
	}
	if claimedMemo != out.ExpectedMemo {
		out.Problems = append(out.Problems, "memo is not "+out.ExpectedMemo)
	}

	if tx == nil {
		if req.TxHash != "" {
			out.Problems = append(out.Problems, "settlement transaction "+req.TxHash+" was not found")
		} else {
			out.Problems = append(out.Problems, "no settlement transaction to check")
		}
	} else {
		out.TxFound = true
		out.TxHash = tx.Hash
		out.TxHeight = tx.Height
		out.TxMemo = tx.Memo
		out.TxCode = tx.Code
		out.TxSucceeded = tx.Code == 0
		if tx.Code != 0 {
			out.Problems = append(out.Problems, fmt.Sprintf("settlement transaction failed (code %d)", tx.Code))
		}
		out.MemoMatch = tx.Memo == out.ExpectedMemo
		if !out.MemoMatch {
			out.Problems = append(out.Problems, "on-chain memo is not "+out.ExpectedMemo)
		}
		if req.TxHash != "" && !strings.EqualFold(tx.Hash, req.TxHash) {
			out.Problems = append(out.Problems, "transaction hash does not match")
		}
	}

	out.Valid = out.HashMatch && out.MemoMatch && out.TxFound && out.TxSucceeded && len(out.Problems) == 0
	return out
}

// VerifyNotaryLocal checks a receipt's Merkle path. Chain anchoring is
// done by CheckNotaryAnchor when a transaction is available.
func VerifyNotaryLocal(r notary.Receipt) notary.Result {
	out := notary.Result{Notary: r.Notary}
	if err := r.CheckProof(); err != nil {
		out.Problems = append(out.Problems, "proof: "+err.Error())
	} else {
		out.Proof = true
	}
	return out
}

// CheckNotaryAnchor finishes a Notary check against a looked-up tx.
func CheckNotaryAnchor(r notary.Receipt, tx *Tx, chainID string, trusted func(string) bool) notary.Result {
	out := VerifyNotaryLocal(r)
	out.TrustedNotary = r.Notary != "" && trusted(r.Notary)
	if r.ChainID != "" && chainID != "" && r.ChainID != chainID {
		out.Problems = append(out.Problems, fmt.Sprintf("the receipt is for chain %q, not %s", r.ChainID, chainID))
	}
	if tx == nil {
		out.Problems = append(out.Problems, "the anchoring transaction was not found")
	} else {
		a := notary.Anchor{Height: tx.Height, Code: tx.Code, Memo: tx.Memo, Timestamp: tx.Timestamp}
		if tx.Signer != "" {
			a.Sends = []notary.Send{{From: tx.Signer, To: tx.Signer}}
		}
		if err := r.CheckAnchor(a); err != nil {
			// Explorer txs may not list the notary-to-self send as Signer
			// alone; retry with the memo/code/height checks only when the
			// send list is empty and the memo matches.
			if tx.Signer == "" {
				if tx.Code != 0 {
					out.Problems = append(out.Problems, fmt.Sprintf("anchor: the transaction failed (code %d)", tx.Code))
				} else if tx.Height != r.Height {
					out.Problems = append(out.Problems, fmt.Sprintf("anchor: the transaction is at height %d, the receipt says %d", tx.Height, r.Height))
				} else if _, _, err := notary.ParseMemo(tx.Memo); err != nil {
					out.Problems = append(out.Problems, "anchor: "+err.Error())
				} else {
					root, size, _ := notary.ParseMemo(tx.Memo)
					if fmt.Sprintf("%x", root) != strings.ToLower(r.Root) || size != r.TreeSize {
						out.Problems = append(out.Problems, "anchor: the transaction's memo names another root or size")
					} else {
						out.Anchored, out.Height, out.Time = true, tx.Height, tx.Timestamp
					}
				}
			} else {
				out.Problems = append(out.Problems, "anchor: "+err.Error())
			}
		} else {
			out.Anchored, out.Height, out.Time = true, tx.Height, tx.Timestamp
		}
	}
	if !out.TrustedNotary {
		out.Problems = append(out.Problems, "the notary "+r.Notary+" isn't one this checker trusts")
	}
	out.Valid = out.Proof && out.Anchored && out.TrustedNotary
	return out
}
