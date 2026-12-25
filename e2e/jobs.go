package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
	"github.com/whoyoujoshin/aether/x/escrow"
)

const dummyImage = "docker.io/library/python@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// PostCheckedJob posts a job whose mock check passes a delivery containing PASS.
func (s *Stack) PostCheckedJob(title string) (string, error) {
	spec := jobs.Spec{
		Title:         title,
		Description:   "e2e checked job: delivery must contain PASS",
		Budget:        "1 AETH",
		DeliverWithin: "24h",
		Check: &jobs.Check{
			Image:          dummyImage,
			Command:        []string{"python3", "/aether/check"},
			TimeoutSeconds: 30,
		},
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	hash := jobs.Hash(raw)
	tx, err := s.Send(s.Accounts["buyer"], jobs.Address(), fmt.Sprintf("%duaeth", jobs.ActionAmount), jobs.PostPrefix+hash)
	if err != nil {
		return "", err
	}
	if err := putBytes(s.JobboardURL()+"/jobs/blobs/"+hash, raw); err != nil {
		return "", err
	}
	id := strings.ToLower(tx)
	if len(id) > jobs.IDLength {
		id = id[:jobs.IDLength]
	}
	return id, nil
}

// OfferOnJob posts a seller offer.
func (s *Stack) OfferOnJob(jobID string) error {
	_, err := s.Send(s.Accounts["seller"], jobs.Address(), fmt.Sprintf("%duaeth", jobs.ActionAmount), jobs.OfferPrefix+jobID+":1 AETH:ready")
	return err
}

// DeliverJob stores the delivery text after the memo lands.
func (s *Stack) DeliverJob(jobID, text string) error {
	raw := []byte(text)
	hash := jobs.Hash(raw)
	_, err := s.Send(s.Accounts["seller"], jobs.Address(), fmt.Sprintf("%duaeth", jobs.ActionAmount), jobs.DeliverPrefix+jobID+":"+hash)
	if err != nil {
		return err
	}
	return putBytes(s.JobboardURL()+"/jobs/blobs/"+hash, raw)
}

// HireJob locks 1 AETH from the buyer to the seller, naming the arbiter.
func (s *Stack) HireJob(jobID string) (uint64, error) {
	_, id, err := s.CreateEscrow(
		s.Accounts["buyer"],
		s.Accounts["seller"].Address,
		s.Accounts["arbiter"].Address,
		"1000000uaeth",
		jobs.TermsPrefix+jobID,
		escrow.ON_EXPIRY_RELEASE,
		72*time.Hour,
	)
	return id, err
}

// PostBond opens a seller bond naming the arbiter.
func (s *Stack) PostBond() (uint64, error) {
	_, id, err := s.CreateEscrow(
		s.Accounts["seller"],
		jobs.Address(),
		"",
		"2000000uaeth",
		escrow.BondTerms(s.Accounts["seller"].Address, s.Accounts["arbiter"].Address),
		escrow.ON_EXPIRY_REFUND,
		200*time.Hour,
	)
	return id, err
}

// Rule asks the arbiter to settle a job.
func (s *Stack) Rule(jobID string) (map[string]any, int, error) {
	deadline := time.Now().Add(45 * time.Second)
	var lastCode int
	var lastBody []byte
	for time.Now().Before(deadline) {
		code, body, err := postJSON(s.ArbiterURL()+"/", "", map[string]string{"jobId": jobID}, nil)
		if err != nil {
			return nil, 0, err
		}
		lastCode, lastBody = code, body
		if code == 200 {
			var out map[string]any
			if err := json.Unmarshal(body, &out); err != nil {
				return nil, code, err
			}
			return out, code, nil
		}
		if code == 202 {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		// job board may lag a block
		if code == 409 || code == 503 {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		return nil, code, fmt.Errorf("arbiter %d: %s", code, body)
	}
	return nil, lastCode, fmt.Errorf("arbiter did not rule job %s: %d %s", jobID, lastCode, lastBody)
}
