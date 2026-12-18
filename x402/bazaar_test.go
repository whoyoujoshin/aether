package x402

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBazaarExtensionShapes(t *testing.T) {
	get := &BazaarSpec{Method: "GET", QueryParams: map[string]string{"addr": "aether1..."}, Required: []string{"addr"},
		Output: &BazaarOutput{Type: "json", Example: map[string]any{"address": "aether1..."}}}
	ext, err := get.Extension()
	if err != nil {
		t.Fatal(err)
	}
	bz, _ := json.Marshal(ext)
	for _, want := range []string{`"queryParams":{"addr":"aether1..."}`, `"enum":["GET","HEAD","DELETE"]`, `"required":["addr"]`, `"$schema":"https://json-schema.org/draft/2020-12/schema"`} {
		if !strings.Contains(string(bz), want) {
			t.Errorf("GET extension lacks %s: %s", want, bz)
		}
	}
	post := &BazaarSpec{Method: "POST", BodyType: "json", Body: map[string]any{"message": "hello", "n": float64(1)}, Required: []string{"message"}}
	ext, err = post.Extension()
	if err != nil {
		t.Fatal(err)
	}
	bz, _ = json.Marshal(ext)
	for _, want := range []string{`"bodyType":"json"`, `"message":{"type":"string"}`, `"n":{"type":"number"}`, `"required":["type","method","bodyType","body"]`} {
		if !strings.Contains(string(bz), want) {
			t.Errorf("POST extension lacks %s: %s", want, bz)
		}
	}
}

func TestBazaarSpecRules(t *testing.T) {
	ok := BazaarSpec{Method: "GET", ServiceName: "Aether chain pulse", Tags: []string{"aether", "blockchain"}, IconURL: "https://explorer.aethchain.org/favicon.png"}
	if _, err := ok.Extension(); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]BazaarSpec{
		"bad method":          {Method: "FETCH"},
		"GET with a body":     {Method: "GET", BodyType: "json", Body: map[string]any{}},
		"POST without body":   {Method: "POST", BodyType: "json"},
		"required not shown":  {Method: "GET", Required: []string{"addr"}},
		"long name":           {Method: "GET", ServiceName: strings.Repeat("a", 33)},
		"non-ascii name":      {Method: "GET", ServiceName: "Æther"},
		"six tags":            {Method: "GET", Tags: []string{"a", "b", "c", "d", "e", "f"}},
		"duplicate tag":       {Method: "GET", Tags: []string{"aether", "Aether"}},
		"ip icon":             {Method: "GET", IconURL: "https://104.105.139.18/icon.png"},
		"loopback icon":       {Method: "GET", IconURL: "http://localhost/icon.png"},
		"digit host icon":     {Method: "GET", IconURL: "http://2130706433/icon.png"},
		"userinfo icon":       {Method: "GET", IconURL: "https://a@example.com/icon.png"},
		"data icon":           {Method: "GET", IconURL: "data:image/png;base64,AAAA"},
		"output without type": {Method: "GET", Output: &BazaarOutput{}},
	} {
		if _, err := s.Extension(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadBazaarSpecRefusesUnknownFields(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.json")
	_ = os.WriteFile(p, []byte(`{"method":"GET","query_params":{"x":"1"}}`), 0o644)
	if _, err := LoadBazaarSpec(p); err == nil {
		t.Fatal("a misspelt field should be refused, not silently dropped")
	}
	_ = os.WriteFile(p, []byte(`{"method":"GET","queryParams":{"x":"1"}}`), 0o644)
	if _, err := LoadBazaarSpec(p); err != nil {
		t.Fatal(err)
	}
}
