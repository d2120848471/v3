package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/d2120848471/v3/ali-slider-go/internal/domain/device"
)

func TestV8OpenDeviceWaitsForSDKCallback(t *testing.T) {
	libraryPath := os.Getenv("ALI_SLIDER_V8_TEST_LIBRARY")
	if libraryPath == "" {
		t.Skip("ALI_SLIDER_V8_TEST_LIBRARY is not set")
	}
	for _, test := range []struct {
		name           string
		callbackFields int
		initialLog3    bool
		omitCallback   bool
		complete       bool
	}{
		{name: "current callback with two logs", callbackFields: 155, complete: true},
		{name: "historical callback with three logs", callbackFields: 111, initialLog3: true},
		{name: "getter cannot replace missing callback", callbackFields: 155, omitCallback: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := validDeviceRuntimeOptions()
			profile, err := device.GenerateProfile(options.Sources.Entropy)
			if err != nil {
				t.Fatal(err)
			}
			resolver := NewKeyResolver(libraryPath)
			defer resolver.Close()
			source, callbackToken, completionToken := v8DeviceInitFixture(t, test.callbackFields, test.initialLog3, test.omitCallback)
			resolver.sdk = cachedSDK{source: source, fetchedAt: resolver.now()}

			var actions []string
			transport := v8RoundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodPost || request.URL.String() != "https://fixture.captcha-open.aliyuncs.com/" {
					return nil, errors.New("unexpected offline initialization request")
				}
				body, err := io.ReadAll(request.Body)
				if err != nil {
					return nil, err
				}
				form, err := url.ParseQuery(string(body))
				if err != nil {
					return nil, err
				}
				action := form.Get("Action")
				if !slices.Contains([]string{"Log1", "Log2", "Log3"}, action) {
					return nil, errors.New("unexpected offline initialization action")
				}
				actions = append(actions, action)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"Success":true,"Code":"Success"}`)),
					Request:    request,
				}, nil
			})
			timeout := 5 * time.Second
			if test.omitCallback {
				timeout = time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			session, err := resolver.OpenDevice(ctx, transport, profile, options)
			if session != nil {
				defer session.Close()
			}
			if test.omitCallback {
				if session != nil || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("OpenDevice() without SDK callback returned session=%t, error=%v", session != nil, err)
				}
			} else {
				if err != nil {
					t.Fatalf("OpenDevice() error = %v", err)
				}
				token, err := session.InitToken()
				if err != nil {
					t.Fatalf("InitToken() error = %v", err)
				}
				if token != callbackToken {
					t.Fatal("initial token did not come from the SDK callback")
				}
				if session.initial.FingerprintFieldCount != test.callbackFields {
					t.Fatalf("initial fingerprint fields = %d, want %d", session.initial.FingerprintFieldCount, test.callbackFields)
				}
			}
			wantActions := []string{"Log1", "Log2"}
			if test.initialLog3 {
				wantActions = append(wantActions, "Log3")
			}
			if test.complete {
				events := []device.InteractionEvent{
					{Type: "mousemove", X: 1, Y: 2, TimeStamp: 700, IsTrusted: true},
				}
				completed, err := session.Complete(ctx, "fixture-getter-argument", events, 0)
				if err != nil {
					t.Fatalf("Complete() error = %v", err)
				}
				if completed.InitToken != callbackToken || completed.VerifyToken != completionToken {
					t.Fatal("completion did not preserve the SDK callback token and use the one-argument getter token")
				}
				if completed.FingerprintFieldCount != 155 || completed.GetterArgumentCount != 1 || completed.InteractionEventCount != len(events) {
					t.Fatalf("completion counts: fields=%d, getter arguments=%d, interactions=%d", completed.FingerprintFieldCount, completed.GetterArgumentCount, completed.InteractionEventCount)
				}
				if completed.RequestCount != len(wantActions) || !slices.Equal(completed.RequestActions, wantActions) {
					t.Fatalf("completion request sequence = %v (%d), want %v", completed.RequestActions, completed.RequestCount, wantActions)
				}
			}
			if !slices.Equal(actions, wantActions) {
				t.Fatalf("transport actions = %v, want %v", actions, wantActions)
			}
			if session != nil && (session.initial.RequestCount != len(wantActions) || !slices.Equal(session.initial.RequestActions, wantActions)) {
				t.Fatalf("initial request sequence = %v (%d), want %v", session.initial.RequestActions, session.initial.RequestCount, wantActions)
			}
		})
	}
}

func v8DeviceInitFixture(t *testing.T, callbackFields int, initialLog3, omitCallback bool) ([]byte, string, string) {
	t.Helper()
	stage := validInitialDeviceStage(t, "53")
	config := validRuntimeProtocolConfig()
	callbackToken := stage.DeviceToken
	if callbackFields != 111 {
		callbackToken = runtimeTokenWithFields(t, config, callbackFields, "53", 2_000_000_000_000, 2_000_000_000_055)
	}
	completionToken := runtimeTokenWithFields(t, config, 155, "53", 2_000_000_000_000, 2_000_000_000_850)
	fixture, err := json.Marshal(struct {
		Config          nativeDeviceConfig `json:"config"`
		CallbackToken   string             `json:"callbackToken"`
		CompletionToken string             `json:"completionToken"`
		EarlyToken      string             `json:"earlyToken"`
		InitialLog3     bool               `json:"initialLog3"`
		OmitCallback    bool               `json:"omitCallback"`
	}{
		Config: nativeConfigFromProtocol(config), CallbackToken: callbackToken,
		CompletionToken: completionToken,
		EarlyToken:      runtimeTokenWithFields(t, config, 111, "53", 2_000_000_000_000, 2_000_000_000_054),
		InitialLog3:     initialLog3, OmitCallback: omitCallback,
	})
	if err != nil {
		t.Fatal(err)
	}
	return []byte(fmt.Sprintf(`(() => {
  const fixture = %s;
  const state = {
    ACCESS_SEC: "access-sec", SESSION_ID_SALT: "session-salt",
    APP_NAME: "fixture-app", APP_KEY: "fixture-key"
  };
  state.deviceConfig = fixture.config;
  state.deviceCallback = token => { state.DeviceToken = token; };
  function sendLog(action, onload) {
    const request = new XMLHttpRequest();
    request.open("POST", "https://fixture.captcha-open.aliyuncs.com/");
    request.onload = onload;
    request.send(new URLSearchParams({Action: action}));
  }
  let interactionCount = 0;
  document.addEventListener("mousemove", event => {
    if (event.isTrusted && event.clientX === 1 && event.clientY === 2 && event.timeStamp === 700) {
      interactionCount += 1;
    }
  });
  // 提前取 token 会自行触发 Log3，不能靠主动调用 getter 凑齐初始化日志。
  window.um = {getToken(argument) {
    if (!state.DeviceToken) {
      sendLog("Log3");
      return fixture.earlyToken;
    }
    if (arguments.length !== 1 || argument !== "fixture-getter-argument" || interactionCount !== 1) {
      throw new Error("invalid fixture completion");
    }
    return fixture.completionToken;
  }};
  const publishCallback = () => {
    if (!fixture.omitCallback) state.deviceCallback(fixture.callbackToken);
  };
  sendLog("Log1", () => {
    queueMicrotask(() => {
      sendLog("Log2", () => {
        setTimeout(() => {
          if (fixture.initialLog3) {
            sendLog("Log3", () => setTimeout(publishCallback, 30));
          } else {
            publishCallback();
          }
        }, 30);
      });
    });
  });
})();`, fixture)), callbackToken, completionToken
}
