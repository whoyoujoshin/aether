package main

import "github.com/whoyoujoshin/aether/notary"

// notaryVerifyResponse is the OpenAPI body of POST /api/verify/notary.
type notaryVerifyResponse struct {
	Valid    bool             `json:"valid"`
	Present  bool             `json:"present"`
	Problems []string         `json:"problems,omitempty"`
	Results  []notary.Result  `json:"results,omitempty"`
	Receipts []notary.Receipt `json:"receipts,omitempty"`
}
