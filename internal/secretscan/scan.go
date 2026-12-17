package secretscan

import (
	"context"
	"strings"
	"sync"

	"github.com/zricethezav/gitleaks/v8/detect"
)

const (
	Engine       = "gitleaks default rules"
	minLineBytes = 20
)

type Finding struct {
	Rule   string
	Values []string
}

var (
	once     sync.Once
	detector *detect.Detector
	loadErr  error
)

func load() (*detect.Detector, error) {
	once.Do(func() {
		detector, loadErr = detect.NewDetectorDefaultConfig()
	})
	return detector, loadErr
}

func Ready() error {
	_, err := load()
	return err
}

func Scan(ctx context.Context, text, path string) ([]Finding, bool) {
	d, err := load()
	if err != nil || ctx.Err() != nil {
		return nil, false
	}
	if strings.TrimSpace(text) == "" {
		return nil, true
	}
	raw := d.DetectContext(ctx, detect.Fragment{Raw: text, FilePath: path})
	if ctx.Err() != nil {
		return nil, false
	}
	out := make([]Finding, 0, len(raw))
	for _, f := range raw {
		if values := pieces(f.Secret); len(values) > 0 {
			out = append(out, Finding{Rule: f.RuleID, Values: values})
		}
	}
	return out, true
}

func pieces(secret string) []string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil
	}
	values := []string{secret}
	if !strings.Contains(secret, "\n") {
		return values
	}
	for _, line := range strings.Split(secret, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) > 0 && strings.ContainsRune("+- ", rune(line[0])) && !strings.HasPrefix(line, "-----") {
			line = line[1:]
		}
		line = strings.TrimSpace(line)
		if len(line) >= minLineBytes && !strings.HasPrefix(line, "-----") {
			values = append(values, line)
		}
	}
	return values
}
