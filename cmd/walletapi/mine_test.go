package main

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMineStartValidation(t *testing.T) {
	keyringDir, keyringBackend = t.TempDir(), "test"
	for body, want := range map[string]string{
		`{"name":"x","threads":0}`:                              "threads must be 1 to",
		`{"name":"x","threads":` + strings.Repeat("9", 4) + `}`: "threads must be 1 to",
		`{"name":"nobody","threads":1}`:                         `nobody.info: key not found`,
		`not json`:                                              "invalid request body",
	} {
		rec := httptest.NewRecorder()
		handleMineStart(rec, httptest.NewRequest(http.MethodPost, "/api/mine/start", strings.NewReader(body)))
		require.Contains(t, rec.Body.String(), want, body)
		require.NotEqual(t, http.StatusOK, rec.Code, body)
	}
	rec := httptest.NewRecorder()
	handleMineStart(rec, httptest.NewRequest(http.MethodGet, "/api/mine/start", nil))
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestMineStatusIdle(t *testing.T) {
	mineCur = nil
	rec := httptest.NewRecorder()
	handleMineStatus(rec, httptest.NewRequest(http.MethodGet, "/api/mine/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"running":false`)
	require.Contains(t, rec.Body.String(), `"submissions":[]`)
	require.Contains(t, rec.Body.String(), `"maxThreads":`+strconv.Itoa(runtime.NumCPU()))
}
