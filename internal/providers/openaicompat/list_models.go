package openaicompat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/requestcontext"
)

const maxModelListBytes = 1 << 20

func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	entries, err := c.ListModelEntries(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids, nil
}

func (c *Client) ListModelEntries(ctx context.Context) ([]providers.ModelListEntry, error) {
	baseURL := c.effectiveBaseURL(ctx)
	if baseURL == "" {
		return nil, providers.ErrModelDiscoveryDestination
	}
	normalizedBaseURL, err := auth.NormalizeBaseURL(&baseURL)
	if err != nil || normalizedBaseURL == nil {
		return nil, providers.ErrModelDiscoveryDestination
	}
	baseURL = *normalizedBaseURL
	listURLs, err := modelListURLs(baseURL)
	if err != nil {
		return nil, providers.ErrModelDiscoveryDestination
	}
	var (
		entries []providers.ModelListEntry
		listErr error
	)
	for _, listURL := range listURLs {
		var status int
		entries, status, listErr = c.listModelsAt(ctx, listURL)
		if c.fixedEndpoint || status != http.StatusNotFound {
			return entries, listErr
		}
	}
	return entries, listErr
}

func modelListURLs(baseURL string) ([]string, error) {
	primary, err := url.JoinPath(baseURL, "models")
	if err != nil {
		return nil, err
	}
	urls := []string{primary}
	parsedBaseURL, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(parsedBaseURL.Path, "/v1") {
		parsedBaseURL.Path = strings.TrimSuffix(parsedBaseURL.Path, "/v1")
		parsedBaseURL.RawPath = ""
		fallback, joinErr := url.JoinPath(parsedBaseURL.String(), "models")
		if joinErr != nil {
			return nil, joinErr
		}
		urls = append(urls, fallback)
	}
	return urls, nil
}

func (c *Client) listModelsAt(ctx context.Context, listURL string) ([]providers.ModelListEntry, int, error) {
	entries, status, err := c.getModelList(ctx, listURL, false)
	if !providers.ModelListNeedsEntity(status) {
		return entries, status, err
	}
	return c.getModelList(ctx, listURL, true)
}

func (c *Client) getModelList(ctx context.Context, listURL string, withEntity bool) ([]providers.ModelListEntry, int, error) {
	var entity io.Reader
	if withEntity {
		entity = bytes.NewReader(providers.EmptyJSONEntity)
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, entity)
	if err != nil {
		return nil, 0, providers.ErrModelDiscoveryDestination
	}
	if withEntity {
		upstream.Header.Set("Content-Type", "application/json")
		upstream.Header.Set("Accept", "application/json")
	}
	c.setAuth(ctx, upstream)
	requestcontext.ApplyWIFTokenType(ctx, upstream)
	requestcontext.ApplyIdentityHeader(ctx, upstream)

	resp, err := c.modelHTTP.Do(upstream)
	if err != nil {
		if errors.Is(err, providers.ErrModelDiscoveryDestination) {
			return nil, 0, providers.ErrModelDiscoveryDestination
		}
		return nil, 0, providers.ErrModelDiscoveryTransport
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, providers.NewModelListStatusErrorFromReader(resp.StatusCode, resp.Body)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes))
	if err != nil {
		return nil, resp.StatusCode, providers.ErrModelDiscoveryTransport
	}
	entries, err := providers.ParseModelEntries(body)
	return entries, resp.StatusCode, err
}

var _ providers.ModelLister = (*Client)(nil)

var _ providers.ModelEntryLister = (*Client)(nil)
