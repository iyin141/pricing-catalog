// Package ecs is the pricing-catalog connector for Open Telekom Cloud
// (T Cloud Public) Elastic Cloud Server virtual machines. It reads the public
// Open Telekom Cloud Price Calculator API, which needs no credentials. See
// DESIGN.md.
package ecs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"pricing-catalog/pkg/catalog"
	"pricing-catalog/pkg/connector"
)

const (
	connectorName  = "otc-ecs"
	serviceName    = "ecs"
	defaultBaseURL = "https://calculator.otc-service.com/en/open-telekom-price-api/"

	// pageSize is the largest page the API serves; its documentation says
	// at most 500 records are returned at a time.
	pageSize       = 500
	maxPages       = 100
	defaultTimeout = 30 * time.Second
	maxBodyBytes   = 16 << 20
)

var _ connector.Connector = (*Connector)(nil)

var (
	errShortPage   = errors.New("page returned no records before the reported total was reached")
	errTooManyRows = errors.New("api returned more records than its reported total")
	errCountDrift  = errors.New("reported record total changed between pages")
)

// Option configures a Connector.
type Option func(*Connector)

// WithReader makes the connector decode one captured API page instead of
// calling the API. The page must hold every record (no paging).
func WithReader(r io.Reader) Option {
	return func(c *Connector) { c.reader = r }
}

// WithHTTPClient sets the HTTP client used for live fetches.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Connector) {
		if client != nil {
			c.httpClient = client
		}
	}
}

// WithBaseURL overrides the API endpoint, without query parameters.
func WithBaseURL(base string) Option {
	return func(c *Connector) {
		if strings.TrimSpace(base) != "" {
			c.baseURL = base
		}
	}
}

// Connector fetches and normalizes Elastic Cloud Server prices.
type Connector struct {
	httpClient *http.Client
	baseURL    string
	reader     io.Reader
}

// New creates the connector. Tests pass WithReader or a test server so they
// never depend on the live API.
func New(opts ...Option) *Connector {
	c := &Connector{
		httpClient: &http.Client{Timeout: defaultTimeout},
		baseURL:    defaultBaseURL,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Name returns the stable connector identifier.
func (c *Connector) Name() string { return connectorName }

// Fetch loads every ECS price row and returns canonical records.
func (c *Connector) Fetch(ctx context.Context) ([]catalog.PricingRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, &connector.SourceError{Connector: connectorName, Err: err}
	}

	sourceURL, err := c.sourceURL()
	if err != nil {
		return nil, &connector.SourceError{Connector: connectorName, Err: err}
	}

	var items []sourceItem
	if c.reader != nil {
		items, err = c.loadReader(ctx)
	} else {
		items, err = c.loadPages(ctx)
	}
	if err != nil {
		return nil, &connector.SourceError{Connector: connectorName, Err: err}
	}

	records, err := normalize(items, sourceURL)
	if err != nil {
		return nil, &connector.SourceError{Connector: connectorName, Err: err}
	}
	return records, nil
}

// sourceURL is the provenance URL stored on every record: the ECS query
// without paging parameters.
func (c *Connector) sourceURL() (string, error) {
	return pageURL(c.baseURL, -1)
}

func pageURL(base string, offset int) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse base url: %w", err)
	}
	q := u.Query()
	q.Set("serviceName", serviceName)
	if offset >= 0 {
		q.Set("limitFrom", strconv.Itoa(offset))
		q.Set("limitMax", strconv.Itoa(pageSize))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *Connector) loadReader(ctx context.Context) ([]sourceItem, error) {
	data, err := readBody(c.reader, maxBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("read payload: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stats, items, err := decodePage(data)
	if err != nil {
		return nil, err
	}
	if stats.Count != len(items) {
		return nil, fmt.Errorf("payload holds %d of %d records; a captured payload must not be paged", len(items), stats.Count)
	}
	return items, nil
}

// loadPages walks the API with limitFrom/limitMax until it has the number
// of records the first page reports in stats.count.
func (c *Connector) loadPages(ctx context.Context) ([]sourceItem, error) {
	var (
		all   []sourceItem
		total = -1
	)

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		u, err := pageURL(c.baseURL, len(all))
		if err != nil {
			return nil, err
		}
		data, err := c.get(ctx, u)
		if err != nil {
			return nil, err
		}

		stats, items, err := decodePage(data)
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", page+1, err)
		}

		if total < 0 {
			total = stats.Count
		} else if stats.Count != total {
			return nil, fmt.Errorf("page %d: %w (%d, then %d)", page+1, errCountDrift, total, stats.Count)
		}

		all = append(all, items...)
		switch {
		case len(all) == total:
			return all, nil
		case len(all) > total:
			return nil, fmt.Errorf("%w: %d > %d", errTooManyRows, len(all), total)
		case len(items) == 0:
			return nil, fmt.Errorf("page %d: %w (%d of %d)", page+1, errShortPage, len(all), total)
		}
	}
	return nil, fmt.Errorf("stopped after %d pages with %d of %d records", maxPages, len(all), total)
}

func (c *Connector) get(ctx context.Context, u string) ([]byte, error) {
	client := c.httpClient
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("fetch: unexpected status %s", resp.Status)
	}

	data, err := readBody(resp.Body, maxBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return data, nil
}

func readBody(r io.Reader, limit int64) ([]byte, error) {
	if r == nil {
		return nil, errors.New("payload reader is nil")
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("payload exceeds %d bytes", limit)
	}
	return data, nil
}
