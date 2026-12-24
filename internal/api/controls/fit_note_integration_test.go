//go:build integration

// #3319 — an upload that introduces an over-long anchor_fit_note is a 400.

package controls_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestUploadBundleRefusesAnOverLongFitNote(t *testing.T) {
	s := setupHTTP(t)
	manifest := `bundle_schema_version: "1"
bundle_id: fit_note_3319
title: "Access review"
implementation_type: manual_attested
anchor_fit: none
anchor_fit_note: ` + strings.Repeat("x", 2001) + "\n"
	body, _ := json.Marshal(map[string]string{"manifest_yaml": manifest})
	req, _ := http.NewRequestWithContext(context.Background(),
		http.MethodPost, s.server.URL+"/v1/controls:upload-bundle", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.adminBear)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "anchor_fit_note exceeds 2000") {
		t.Fatalf("upload = %d %s, want 400 about the note", resp.StatusCode, raw)
	}
}
