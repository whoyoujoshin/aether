package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/whoyoujoshin/aether/jobs"
)

// About texts (jobs.AboutPrefix) read from the job board host, checked
// against their hash. A hash's text never changes; a miss is retried
// after jobSpecMissTTL.
var aboutTexts, aboutMisses sync.Map

// aboutTextFor reads an about text for agentprofile.Sources.AboutText:
// nil, nil without a host or when the host doesn't have it.
func aboutTextFor(ctx context.Context) func(hash string) (*jobs.AboutText, error) {
	return func(hash string) (*jobs.AboutText, error) {
		if jobBoardURL == "" || !jobs.ValidHash(hash) {
			return nil, nil
		}
		if v, ok := aboutTexts.Load(hash); ok {
			return v.(*jobs.AboutText), nil
		}
		if v, ok := aboutMisses.Load(hash); ok && time.Since(v.(time.Time)) < jobSpecMissTTL {
			return nil, nil
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(jobBoardURL, "/")+"/blobs/"+hash, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			aboutMisses.Store(hash, time.Now())
			return nil, nil
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, jobs.MaxAboutBytes+1))
		if err != nil || resp.StatusCode != http.StatusOK || jobs.Hash(b) != hash {
			return nil, err
		}
		a, err := jobs.DecodeAbout(b)
		if err != nil {
			aboutMisses.Store(hash, time.Now())
			return nil, nil
		}
		aboutTexts.Store(hash, &a)
		aboutMisses.Delete(hash)
		return &a, nil
	}
}
