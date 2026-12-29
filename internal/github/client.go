package github

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// PullRequestEvent is the minimal GitHub pull_request webhook payload needed by VeriPR.
type PullRequestEvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		Title   string `json:"title"`
		DiffURL string `json:"diff_url"`
		Head    struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
	} `json:"repository"`
}

// VerifySignature validates the GitHub X-Hub-Signature-256 header against the raw payload.
func VerifySignature(secret string, payload []byte, sigHeader string) bool {
	if secret == "" {
		return true
	}
	const prefix = "sha256="
	if !strings.HasPrefix(sigHeader, prefix) {
		return false
	}
	gotHex := strings.TrimPrefix(sigHeader, prefix)
	gotMAC, err := hex.DecodeString(gotHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := mac.Sum(nil)
	return hmac.Equal(gotMAC, expected)
}

// Client interacts with the GitHub REST API for fetching PR diffs and posting comments.
type Client struct {
	token      string
	apiBaseURL string
	httpClient *http.Client
}

// NewClient creates a GitHub REST API client.
func NewClient(token string) *Client {
	return &Client{
		token:      token,
		apiBaseURL: "https://api.github.com",
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// FetchPRDiff fetches the unified diff for a pull request.
func (c *Client) FetchPRDiff(ctx context.Context, repoFullName string, prNumber int) (string, error) {
	url := fmt.Sprintf("%s/repos/%s/pulls/%d", c.apiBaseURL, repoFullName, prNumber)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github.v3.diff")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch PR diff: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read PR diff: %w", err)
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("github diff api error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return string(body), nil
}

// PostIssueComment posts a Markdown summary comment on a pull request.
func (c *Client) PostIssueComment(ctx context.Context, repoFullName string, prNumber int, markdownBody string) error {
	if c.token == "" {
		return fmt.Errorf("GITHUB_TOKEN is not configured")
	}
	url := fmt.Sprintf("%s/repos/%s/issues/%d/comments", c.apiBaseURL, repoFullName, prNumber)
	payload, err := json.Marshal(map[string]string{"body": markdownBody})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("post PR comment: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("github comment api error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
