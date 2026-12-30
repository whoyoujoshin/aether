package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/whoyoujoshin/aether/paywall"
)

// The --promise-* flags (answer promises, docs/ANSWER-PROMISES.md) and
// the --paid-responses flags (pay-once retrieval, docs/PAID-RETRIEVAL.md).
// Both are off unless set.
type narrowFlagSet struct {
	nonEmpty             *bool
	fields, fresh        *string
	paidDir, paidKeyFile *string
	paidMaxMB            *int64
}

func addNarrowFlags(fs *flag.FlagSet) *narrowFlagSet {
	return &narrowFlagSet{
		nonEmpty:    fs.Bool("promise-nonempty", false, "promise, in every signed offer, that a paid answer is not empty (docs/ANSWER-PROMISES.md). An upstream answer that breaks a promise is not served: the buyer gets a 502 and may present the same payment again. Needs --receipt-key or --offer-receipt-key"),
		fields:      fs.String("promise-fields", "", `promise that a paid answer is a JSON object holding these fields, comma-separated; a dot steps into an object: "price,quote.pair"`),
		fresh:       fs.String("promise-fresh", "", `promise that a paid answer is fresh: field=age, e.g. "asOf=60s". The field holds the time the answer's data is from (RFC 3339, or unix seconds), and it is no older than the age when the answer is given`),
		paidDir:     fs.String("paid-responses", "", "keep each paid response, encrypted, for 24 hours in this directory, and give it again only to the account that paid, on a request it signs (GET /x402/paid/<purchase id>, docs/PAID-RETRIEVAL.md). Needs --paid-responses-key. Paywalls paid to the same address may share it"),
		paidKeyFile: fs.String("paid-responses-key", "", "file holding the key --paid-responses is encrypted under (made, mode 0600, if it isn't there). Keep it outside that directory and off its backups"),
		paidMaxMB:   fs.Int64("paid-responses-max-mb", 0, "the most disk the kept responses may take, in MiB (0: 1024). Past it a paid response is served and not kept"),
	}
}

func (f *narrowFlagSet) promise() (*paywall.AnswerPromise, error) {
	if !*f.nonEmpty && *f.fields == "" && *f.fresh == "" {
		return nil, nil
	}
	p := &paywall.AnswerPromise{NonEmpty: *f.nonEmpty}
	for _, s := range strings.Split(*f.fields, ",") {
		if s = strings.TrimSpace(s); s != "" {
			p.Fields = append(p.Fields, s)
		}
	}
	if *f.fresh != "" {
		field, age, ok := strings.Cut(*f.fresh, "=")
		d, err := time.ParseDuration(strings.TrimSpace(age))
		if !ok || err != nil || d < time.Second || d%time.Second != 0 {
			return nil, fmt.Errorf(`--promise-fresh %q: want field=age in whole seconds, e.g. "asOf=60s"`, *f.fresh)
		}
		p.Freshness = &paywall.AnswerFreshness{Field: strings.TrimSpace(field), MaxAgeSeconds: int64(d / time.Second)}
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func (f *narrowFlagSet) retrieval() (*paywall.RetrievalConfig, error) {
	if *f.paidDir == "" {
		if *f.paidKeyFile != "" {
			return nil, errors.New("--paid-responses-key needs --paid-responses")
		}
		return nil, nil
	}
	if *f.paidKeyFile == "" {
		return nil, errors.New("--paid-responses needs --paid-responses-key: the file holding the key the kept responses are encrypted under")
	}
	key, err := paywall.LoadOrCreatePaidKey(*f.paidKeyFile)
	if err != nil {
		return nil, fmt.Errorf("--paid-responses-key: %w", err)
	}
	store, err := paywall.OpenPaidStore(*f.paidDir, key)
	if err != nil {
		return nil, fmt.Errorf("--paid-responses: %w", err)
	}
	if *f.paidMaxMB < 0 {
		return nil, errors.New("--paid-responses-max-mb can't be negative")
	}
	store.SetMaxBytes(*f.paidMaxMB << 20) // 0: the default
	return &paywall.RetrievalConfig{Store: store}, nil
}
