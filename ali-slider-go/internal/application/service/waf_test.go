package service_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/d2120848471/v3/ali-slider-go/internal/application/service"
)

func TestValidateWAFURLPublicHTTPSContract(t *testing.T) {
	const prefix = "https://example.com/"
	pathBytes := service.MaxWAFURLBytes - len(prefix)
	// 多字节路径使边界测试能够区分字节数与字符数。
	maxURL := prefix + strings.Repeat("界", pathBytes/3) + strings.Repeat("a", pathBytes%3)
	maxLabel := strings.Repeat("a", 63)
	maxHost := strings.Join([]string{maxLabel, maxLabel, maxLabel, strings.Repeat("b", 61)}, ".")

	cases := []struct {
		name  string
		value string
		valid bool
	}{
		{"public_domain", "https://example.com", true},
		{"path_and_query", "https://sub.example.com/page?token=fixture", true},
		{"explicit_443", "https://example.com:443/page", true},
		{"uppercase_host", "https://SUB.EXAMPLE.COM/page", true},
		{"absolute_domain", "https://sub.example.com./page", true},
		{"punycode", "https://xn--fsqu00a.com/page", true},
		{"encoded_hash_in_path", "https://example.com/page%23section", true},
		{"max_url_bytes", maxURL, true},
		{"max_label_length", "https://" + maxLabel + ".com", true},
		{"max_host_length", "https://" + maxHost, true},
		{"empty", "", false},
		{"over_url_byte_limit", maxURL + "a", false},
		{"leading_space", " https://example.com", false},
		{"trailing_space", "https://example.com ", false},
		{"leading_tab", "\thttps://example.com", false},
		{"embedded_newline", "https://example.com/path\nsecret", false},
		{"http", "http://example.com", false},
		{"file", "file:///tmp/page", false},
		{"relative", "/page", false},
		{"opaque", "https:example.com", false},
		{"empty_host", "https:///page", false},
		{"username", "https://user@example.com", false},
		{"credentials", "https://user:secret-password@example.com/?signature=secret-signature", false},
		{"fragment", "https://example.com/#secret", false},
		{"empty_fragment", "https://example.com/#", false},
		{"empty_port", "https://example.com:", false},
		{"noncanonical_port", "https://example.com:0443", false},
		{"other_port", "https://example.com:8443", false},
		{"invalid_port", "https://example.com:https", false},
		{"ipv4_loopback", "https://127.0.0.1", false},
		{"ipv4_public", "https://8.8.8.8", false},
		{"absolute_ipv4", "https://8.8.8.8.", false},
		{"ipv6_loopback", "https://[::1]", false},
		{"ipv6_public", "https://[2001:4860:4860::8888]", false},
		{"short_ipv4", "https://127.1", false},
		{"integer_ipv4", "https://2130706433", false},
		{"single_label", "https://localhost", false},
		{"over_label_length", "https://" + maxLabel + "a.com", false},
		{"over_host_length", "https://" + maxHost + "b", false},
		{"empty_label", "https://sub..example.com", false},
		{"leading_hyphen", "https://-sub.example.com", false},
		{"trailing_hyphen", "https://sub-.example.com", false},
		{"underscore", "https://sub_name.example.com", false},
		{"unicode_host", "https://例子.com", false},
		{"escaped_host", "https://%65xample.com", false},
		{"numeric_tld", "https://example.123", false},
	}
	for _, suffix := range []string{"localhost", "local", "internal", "lan", "home", "test", "invalid", "example", "onion"} {
		cases = append(cases, struct {
			name  string
			value string
			valid bool
		}{"reserved_" + suffix, "https://api." + suffix, false})
	}

	invalid := service.ValidateWAFURL("")
	if invalid == nil {
		t.Fatal("empty URL accepted")
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			err := service.ValidateWAFURL(test.value)
			if test.valid {
				if err != nil {
					t.Fatalf("valid public HTTPS URL rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("invalid URL accepted")
			}
			if err.Error() != invalid.Error() {
				t.Fatal("invalid URL must return a fixed diagnostic without input details")
			}
		})
	}
}

func TestWAFFormattingRedactsSensitiveFields(t *testing.T) {
	const secret = "waf-sensitive-fixture"
	request := service.WAFRequest{
		PageURL: "https://example.com/" + secret + "?token=" + secret,
		Proxy:   "socks5h://" + secret + ":" + secret + "@proxy.example.com:1080",
	}
	outcome := service.WAFOutcome{
		SceneID: secret, CaptchaType: secret, VerifyCode: secret,
		UAToken: secret + "-token", UASig: secret + "-signature",
		UAHeaders: map[string]string{"Authorization": secret, "User-Agent": secret},
	}
	for _, test := range []struct {
		name  string
		value any
	}{
		{"request", request}, {"request_pointer", &request},
		{"outcome", outcome}, {"outcome_pointer", &outcome},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
				formatted := fmt.Sprintf(format, test.value)
				if formatted == "" || strings.Contains(formatted, secret) {
					t.Fatalf("format %q did not provide a redacted representation", format)
				}
			}
		})
	}
}

func TestWAFFailurePreservesCauseWithoutExposingIt(t *testing.T) {
	const secret = "waf-sensitive-fixture"
	cause := errors.New(secret)
	wrappedCause := fmt.Errorf("upstream body %s: %w", secret, cause)
	failure := &service.WAFFailure{Kind: service.WAFFailureSource, Cause: wrappedCause}
	wrappedFailure := fmt.Errorf("request failed: %w", failure)
	if !errors.Is(failure, cause) || !errors.Is(wrappedFailure, cause) || errors.Unwrap(failure) != wrappedCause {
		t.Fatal("WAF failure did not preserve the original error chain")
	}
	if errors.Is(failure, errors.New(secret)) {
		t.Fatal("distinct errors with the same text must not match")
	}
	for _, format := range []string{"%v", "%+v", "%s", "%q"} {
		if strings.Contains(fmt.Sprintf(format, wrappedFailure), secret) {
			t.Fatalf("format %q exposed the upstream cause", format)
		}
	}
	if failure.Error() == "" || failure.Error() != (&service.WAFFailure{Kind: service.WAFFailureRuntime}).Error() {
		t.Fatal("WAF failure must provide a fixed diagnostic")
	}
	var nilFailure *service.WAFFailure
	if errors.Unwrap(nilFailure) != nil || errors.Unwrap(&service.WAFFailure{}) != nil {
		t.Fatal("WAF failure without a cause must unwrap to nil")
	}
}
