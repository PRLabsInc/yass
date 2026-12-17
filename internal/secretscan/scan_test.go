package secretscan

import (
	"context"
	"strings"
	"sync"
	"testing"
)

const body = "x7Kq2Lm9" + "Zp4Vt8Wn" + "3Rb6Yc1D" + "f5Hj0Gs2" + "AeUi"

func keyBlock() string {
	return "-----BEGIN OPENSSH " + "PRIVATE KEY-----\n" +
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW\n" +
		"QyNTUxOQAAACD7Kq2Lm9Zp4Vt8Wn3Rb6Yc1Df5Hj0Gs2AeUix7Kq2Lm9ZpAAAAJh4Vt8Wn\n" +
		"3Rb6Yc1Df5Hj0Gs2AeUix7Kq2Lm9Zp4Vt8Wn3Rb6\n" +
		"-----END OPENSSH " + "PRIVATE KEY-----"
}

func rules(findings []Finding) string {
	var ids []string
	for _, f := range findings {
		ids = append(ids, f.Rule)
	}
	return strings.Join(ids, ",")
}

func TestScanFindsCommonSecretShapes(t *testing.T) {
	if err := Ready(); err != nil {
		t.Fatalf("scanner did not load: %v", err)
	}
	ctx := context.Background()
	cases := []struct {
		name, text, secret, rule string
	}{
		{"GitHub token", "git push https://example.test\ntoken gh" + "p_" + body + "\n", "gh" + "p_" + body, "github-pat"},
		{"password in an env file", "DEBUG=true\nDB_PASSWORD=" + body[:24] + "\n", body[:24], "generic-api-key"},
		{"bearer header in a curl command", `curl -H "Authorization: Bearer ` + body + body[:4] + `" https://api.example.test/v1/me`, body + body[:4], "curl-auth-header"},
		{"private key", "saved:\n" + keyBlock() + "\n", keyBlock(), "private-key"},
	}
	for _, tc := range cases {
		findings, ok := Scan(ctx, tc.text, "")
		if !ok || len(findings) != 1 || findings[0].Rule != tc.rule || findings[0].Values[0] != tc.secret {
			t.Fatalf("%s: ok %v, rules %q, findings %+v", tc.name, ok, rules(findings), findings)
		}
	}
}

func TestScanLeavesOrdinaryTextAlone(t *testing.T) {
	ctx := context.Background()
	for name, text := range map[string]string{
		"test output":     "F [100%]\ntest_cart.py:4: AssertionError\n1 failed in 0.04s\n",
		"hashes and ids":  "commit 3f6d25c9d53a20e46ffb7f868402dfcd8d90767d sandbox yx_b95ba40d id 7d27edb4-d87e-4801-9ae7-b9986489f475\n",
		"redaction marks": "key = '[redacted: PAYMENTS_KEY]' token=[redacted: sandbox token] api_key=[redacted: anthropic key]\n",
		"empty":           "  \n",
	} {
		if findings, ok := Scan(ctx, text, ""); !ok || len(findings) != 0 {
			t.Fatalf("%s: ok %v, flagged %+v", name, ok, findings)
		}
	}
}

func TestScanSaysWhenItDidNotFinish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	findings, ok := Scan(ctx, "DB_PASSWORD="+body[:24]+"\n", "")
	if ok || findings != nil {
		t.Fatalf("a cancelled scan must report that it did not finish: ok %v, %+v", ok, findings)
	}
}

func TestMultiLineSecretIsAlsoKnownLineByLine(t *testing.T) {
	inDiff := "+" + strings.ReplaceAll(keyBlock(), "\n", "\n+")
	got := pieces(inDiff)
	want := strings.Split(keyBlock(), "\n")[1:4]
	if len(got) != 4 || got[0] != inDiff {
		t.Fatalf("pieces = %q", got)
	}
	for i, line := range want {
		if got[i+1] != line {
			t.Fatalf("piece %d = %q, want %q", i+1, got[i+1], line)
		}
	}
	if single := pieces("  abc123  "); len(single) != 1 || single[0] != "abc123" {
		t.Fatalf("single-line pieces = %q", single)
	}
	if pieces("  ") != nil {
		t.Fatalf("an empty secret has no pieces")
	}
}

func TestScanIsSafeFromManyGoroutines(t *testing.T) {
	text := "DB_PASSWORD=" + body[:24] + "\n"
	var wg sync.WaitGroup
	results := make([]int, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			findings, ok := Scan(context.Background(), text, "")
			if ok {
				results[i] = len(findings)
			}
		}()
	}
	wg.Wait()
	for i, n := range results {
		if n != 1 {
			t.Fatalf("goroutine %d found %d secrets, want 1", i, n)
		}
	}
}
