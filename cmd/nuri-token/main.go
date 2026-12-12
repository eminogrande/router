package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	var nameOrID string
	switch args[0] {
	case "add":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			_, _ = fmt.Fprintln(stderr, "usage: nuri-token add <name>")
			return 2
		}
		nameOrID = args[1]
	case "list":
		if len(args) != 1 {
			_, _ = fmt.Fprintln(stderr, "usage: nuri-token list")
			return 2
		}
	case "revoke":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			_, _ = fmt.Fprintln(stderr, "usage: nuri-token revoke <id>")
			return 2
		}
		nameOrID = args[1]
	default:
		printUsage(stderr)
		return 2
	}

	routerURL := strings.TrimRight(strings.TrimSpace(getenv("ROUTER_URL")), "/")
	bearer := strings.TrimSpace(getenv("ROUTER_INTERNAL_BEARER"))
	if routerURL == "" || bearer == "" {
		_, _ = fmt.Fprintln(stderr, "ROUTER_URL and ROUTER_INTERNAL_BEARER are required")
		return 2
	}
	parsedURL, err := url.Parse(routerURL + "/v1/internal/nuri-keys")
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		_, _ = fmt.Fprintln(stderr, "ROUTER_URL must be an absolute HTTP(S) URL")
		return 2
	}

	client := &http.Client{Timeout: 10 * time.Second}
	var response *http.Response
	switch args[0] {
	case "add":
		body, _ := json.Marshal(map[string]string{"name": nameOrID})
		response, err = doRequest(ctx, client, http.MethodPost, parsedURL.String(), bearer, body)
	case "list":
		response, err = doRequest(ctx, client, http.MethodGet, parsedURL.String(), bearer, nil)
	case "revoke":
		parsedURL.Path += "/" + url.PathEscape(nameOrID)
		response, err = doRequest(ctx, client, http.MethodDelete, parsedURL.String(), bearer, nil)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "request failed: %v\n", err)
		return 1
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "could not read response")
		return 1
	}
	expectedStatus := http.StatusOK
	if args[0] == "add" {
		expectedStatus = http.StatusCreated
	}
	if response.StatusCode != expectedStatus {
		var apiError struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &apiError) == nil && apiError.Error != "" {
			_, _ = fmt.Fprintf(stderr, "server returned %s: %s\n", response.Status, apiError.Error)
		} else {
			_, _ = fmt.Fprintf(stderr, "server returned %s\n", response.Status)
		}
		return 1
	}
	var formatted bytes.Buffer
	if json.Indent(&formatted, body, "", "  ") != nil {
		_, _ = fmt.Fprintln(stderr, "server returned invalid JSON")
		return 1
	}
	formatted.WriteByte('\n')
	_, _ = stdout.Write(formatted.Bytes())
	return 0
}

func doRequest(ctx context.Context, client *http.Client, method, endpoint, bearer string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	return resp, nil
}

func printUsage(writer io.Writer) {
	_, _ = fmt.Fprintln(writer, "usage: nuri-token add <name> | list | revoke <id>")
}
