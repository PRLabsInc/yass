package tunnel

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/PRLabsInc/yass/internal/protocol"
)

func (c *Client) Playback(ctx context.Context, idOrName string, opts protocol.PlaybackOptions) (*protocol.PlaybackResponse, error) {
	q := url.Values{}
	if opts.From > 0 {
		q.Set("from", strconv.Itoa(opts.From))
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.NoSteps {
		q.Set("steps", "false")
	}
	if opts.NoOutput {
		q.Set("output", "false")
	}
	path := "/v1/sandboxes/" + url.PathEscape(idOrName) + "/playback"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out protocol.PlaybackResponse
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PlaybackDiff(ctx context.Context, idOrName, checkpoint string) (*protocol.PlaybackDiffResponse, error) {
	q := url.Values{"checkpoint": {checkpoint}}
	var out protocol.PlaybackDiffResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/playback/diff?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PlaybackBlame(ctx context.Context, idOrName, path, checkpoint string) (*protocol.PlaybackBlameResponse, error) {
	q := url.Values{"path": {path}}
	if checkpoint != "" {
		q.Set("checkpoint", checkpoint)
	}
	var out protocol.PlaybackBlameResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/playback/blame?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PlaybackExport(ctx context.Context, idOrName string, content bool) (*protocol.PlaybackExport, error) {
	path := "/v1/sandboxes/" + url.PathEscape(idOrName) + "/playback/export"
	if !content {
		path += "?content=false"
	}
	var out protocol.PlaybackExport
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		if strings.Contains(err.Error(), "404 page not found") {
			return nil, fmt.Errorf("this server is too old to export a Playback: update the server and try again")
		}
		return nil, err
	}
	return &out, nil
}

func (c *Client) PlaybackPropose(ctx context.Context, idOrName string, req protocol.PlaybackProposalRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/playback/proposals", req, nil)
}

func (c *Client) PlaybackFork(ctx context.Context, idOrName string, req protocol.PlaybackForkRequest) (*protocol.PlaybackForkResponse, error) {
	var out protocol.PlaybackForkResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(idOrName)+"/playback/fork", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
