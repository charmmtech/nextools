package access

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	getRulesPath   = "/charmmtech.access.v1.AccessService/GetRules"
	maxRulesAnswer = 4 << 20
)

// TokenSource returns an access token for the calling service's own Keycloak client.
type TokenSource func(ctx context.Context) (string, error)

// FromService reads the rules from the access service at baseURL, such as http://access:8080. It
// speaks the Connect protocol's JSON form directly, so services need no generated access client.
// A nil client means http.DefaultClient; Refresh sets the timeout.
func FromService(baseURL string, token TokenSource, client *http.Client) Source {
	if client == nil {
		client = http.DefaultClient
	}
	url := strings.TrimRight(baseURL, "/") + getRulesPath
	return func(ctx context.Context, knownVersion int64) (Rules, error) {
		bearer, err := token(ctx)
		if err != nil {
			return Rules{}, fmt.Errorf("get access rules: %w", err)
		}
		// Protobuf's JSON form writes 64-bit numbers as strings.
		body, err := json.Marshal(map[string]string{"knownVersion": fmt.Sprint(knownVersion)})
		if err != nil {
			return Rules{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return Rules{}, err
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimPrefix(bearer, "Bearer "))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")

		res, err := client.Do(req)
		if err != nil {
			return Rules{}, fmt.Errorf("get access rules: %w", err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxRulesAnswer))
		if err != nil {
			return Rules{}, fmt.Errorf("get access rules: %w", err)
		}
		if res.StatusCode != http.StatusOK {
			var refusal struct{ Code, Message string }
			_ = json.Unmarshal(raw, &refusal)
			return Rules{}, fmt.Errorf("get access rules: HTTP %d %s %s", res.StatusCode, refusal.Code, refusal.Message)
		}

		var answer struct {
			Version   int64 `json:"version,string"`
			Unchanged bool  `json:"unchanged"`
			Roles     []struct {
				Name        string   `json:"name"`
				Permissions []string `json:"permissions"`
			} `json:"roles"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			return Rules{}, fmt.Errorf("read access rules: %w", err)
		}
		rules := Rules{Version: answer.Version, Unchanged: answer.Unchanged, Roles: make(map[string][]string, len(answer.Roles))}
		for _, role := range answer.Roles {
			rules.Roles[role.Name] = role.Permissions
		}
		return rules, nil
	}
}
