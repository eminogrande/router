package proxy_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"weave-os/router/internal/dispatch"
	"weave-os/router/internal/ingress"
	"weave-os/router/internal/providers"
	"weave-os/router/internal/router"
	"weave-os/router/internal/router/policy"
)

// The Auto walk must keep a vision turn intact: the image bytes and the tool
// definitions have to reach the retry route unchanged, and the answer has to
// come from the pixels. The synthetic image below is a solid square whose
// colour never appears in the prompt, so only an upstream that really decodes
// the payload can answer it.
var autoImagePalette = []struct {
	name string
	rgb  color.RGBA
}{
	{name: "crimson", rgb: color.RGBA{R: 220, G: 20, B: 60, A: 255}},
	{name: "teal", rgb: color.RGBA{R: 0, G: 128, B: 128, A: 255}},
	{name: "amber", rgb: color.RGBA{R: 255, G: 191, B: 0, A: 255}},
	{name: "violet", rgb: color.RGBA{R: 138, G: 43, B: 226, A: 255}},
}

func autoImageSyntheticPNG(t *testing.T, want color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		for y := range 8 {
			img.Set(x, y, want)
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func autoImagePaletteName(rgb color.RGBA) (string, bool) {
	for _, entry := range autoImagePalette {
		if entry.rgb == rgb {
			return entry.name, true
		}
	}
	return "", false
}

// autoImagePrompt asks for the colour of the square without ever naming a
// colour, so a text-only model cannot guess the answer from the prompt.
const autoImagePrompt = "Look at the attached picture and report the colour of the square with a single word."

func autoImageChatBody(t *testing.T) []byte {
	t.Helper()
	return []byte(`{"model":"auto","stream":false,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,` +
		base64.StdEncoding.EncodeToString(autoImageSyntheticPNG(t, autoImagePalette[0].rgb)) +
		`"}},{"type":"text","text":"` + autoImagePrompt + `"}]}],"tools":[{"type":"function","function":{"name":"report_color","description":"Report the observed colour","parameters":{"type":"object","properties":{"color":{"type":"string"}},"required":["color"]}}}]}`)
}

func autoImageMessagesBody(t *testing.T) []byte {
	return []byte(`{"model":"auto","stream":false,"max_tokens":64,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` +
		base64.StdEncoding.EncodeToString(autoImageSyntheticPNG(t, autoImagePalette[0].rgb)) +
		`"}},{"type":"text","text":"` + autoImagePrompt + `"}]}],"tools":[{"name":"report_color","description":"Report the observed colour","input_schema":{"type":"object","properties":{"color":{"type":"string"}},"required":["color"]}}]}`)
}

// autoImageRequest builds the inbound request for a surface, carrying the
// synthetic image and one tool definition.
func autoImageRequest(t *testing.T, surface string, stream bool) []byte {
	t.Helper()
	body := autoImageChatBody(t)
	if surface == "messages" {
		body = autoImageMessagesBody(t)
	}
	if stream {
		body = []byte(strings.Replace(string(body), `"stream":false`, `"stream":true`, 1))
	}
	return body
}

// autoImageFake is an upstream that behaves like a real provider: it decodes
// the image it was given and answers from the pixels. A request whose image
// was dropped, rewritten or replaced by a text placeholder cannot be answered
// and is refused instead. Models outside visionModels are text-only and refuse
// any image-bearing request, whichever provider hosts them.
type autoImageFake struct {
	mu           sync.Mutex
	bodies       [][]byte
	requests     []string
	visionModels []string
	// unavailable marks the route as down.
	unavailable bool
	// partial streams a fragment of an answer and then breaks the stream.
	partial bool
	// cancel cancels the turn context while the route is serving.
	cancel context.CancelFunc
	// answer overrides the pixel-derived answer when set.
	answer string
}

func (f *autoImageFake) SupportsSubscriptions() bool { return false }

func (f *autoImageFake) Passthrough(context.Context, providers.PreparedRequest, http.ResponseWriter, *http.Request) error {
	return providers.ErrNotImplemented
}

func (f *autoImageFake) servesVision(model string) bool {
	return slices.Contains(f.visionModels, model)
}

func (f *autoImageFake) Proxy(ctx context.Context, _ router.Decision, prep providers.PreparedRequest, w http.ResponseWriter, _ *http.Request) error {
	model := gjson.GetBytes(prep.Body, "model").Str
	f.mu.Lock()
	f.bodies = append(f.bodies, append([]byte(nil), prep.Body...))
	f.requests = append(f.requests, model)
	f.mu.Unlock()
	if f.cancel != nil {
		f.cancel()
	}
	if f.unavailable {
		return &providers.UpstreamErrorResponse{
			Status: http.StatusServiceUnavailable,
			Body:   []byte(`{"error":{"message":"upstream unavailable"}}`),
		}
	}
	if !f.servesVision(model) {
		return &providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"This model is not a multimodal model; image input is not supported."}}`),
		}
	}
	answer, err := autoImageAnswerFromPixels(prep.Body, f.answer)
	if err != nil {
		return err
	}
	if f.partial {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+model+`","choices":[{"index":0,"delta":{"role":"assistant","content":"`+answer+`"},"finish_reason":null}]}`+"\n\n")
		return io.ErrUnexpectedEOF
	}
	if gjson.GetBytes(prep.Body, "stream").Bool() {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+model+`","choices":[{"index":0,"delta":{"role":"assistant","content":"`+answer+`"},"finish_reason":null}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"`+model+`","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2}}`+"\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","created":1,"model":"`+model+`","choices":[{"index":0,"message":{"role":"assistant","content":"`+answer+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":2,"total_tokens":11}}`)
	return nil
}

func (f *autoImageFake) seen() ([][]byte, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bodies := make([][]byte, len(f.bodies))
	for i, body := range f.bodies {
		bodies[i] = append([]byte(nil), body...)
	}
	return bodies, append([]string(nil), f.requests...)
}

// autoImageAnswerFromPixels decodes the first image of a chat-style upstream
// body and reports the colour it actually sees.
func autoImageAnswerFromPixels(body []byte, override string) (string, error) {
	if override != "" {
		return override, nil
	}
	urls := autoImageDataURLs(body)
	if len(urls) == 0 {
		return "", &providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"no image payload reached the upstream"}}`),
		}
	}
	url := urls[0]
	idx := strings.Index(url, ";base64,")
	if idx < 0 {
		return "", &providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"image payload is not base64"}}`),
		}
	}
	raw, err := base64.StdEncoding.DecodeString(url[idx+len(";base64,"):])
	if err != nil {
		return "", &providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"image payload is not decodable"}}`),
		}
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", &providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"image payload is not a png"}}`),
		}
	}
	r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
	name, known := autoImagePaletteName(color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 255})
	if !known {
		return "", &providers.UpstreamErrorResponse{
			Status: http.StatusBadRequest,
			Body:   []byte(`{"error":{"message":"image colour is outside the known palette"}}`),
		}
	}
	return fmt.Sprintf("The square is %s.", name), nil
}

func autoImageToolsInBody(body []byte) []string {
	var names []string
	gjson.GetBytes(body, "tools").ForEach(func(_, tool gjson.Result) bool {
		name := tool.Get("function.name").Str
		if name == "" {
			name = tool.Get("name").Str
		}
		if name != "" {
			names = append(names, name)
		}
		return true
	})
	return names
}

func autoImageDataURLs(body []byte) []string {
	var urls []string
	gjson.GetBytes(body, "messages").ForEach(func(_, message gjson.Result) bool {
		message.Get("content").ForEach(func(_, part gjson.Result) bool {
			if part.Get("type").Str == "image_url" {
				urls = append(urls, part.Get("image_url.url").Str)
			}
			return true
		})
		return true
	})
	return urls
}

// autoImageRouter is a router that honours the per-request exclusions the
// Auto walk accumulates, like the production router does. It always ranks the
// text-only route first so the turn starts on a route that refuses the image.
type autoImageRouter struct {
	choices []router.Decision
	mu      sync.Mutex
	calls   int
}

func (r *autoImageRouter) Route(_ context.Context, req router.Request) (router.Decision, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	for _, choice := range r.choices {
		if _, enabled := req.EnabledProviders[choice.Provider]; !enabled {
			continue
		}
		if _, excluded := req.Candidates.ExcludedModels[choice.Model]; excluded {
			continue
		}
		d := choice
		md := &router.RoutingMetadata{
			CandidateModels:    make([]string, 0, len(r.choices)),
			CandidateProviders: make(map[string]string, len(r.choices)),
		}
		for _, candidate := range r.choices {
			md.CandidateModels = append(md.CandidateModels, candidate.Model)
			md.CandidateProviders[candidate.Model] = candidate.Provider
		}
		d.Metadata = md
		return d, nil
	}
	return router.Decision{}, policy.ErrNoRoutableModels
}

func (r *autoImageRouter) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func autoImageHarness(t *testing.T, primary, vision *autoImageFake) (*autoTransientHarness, *autoImageRouter) {
	t.Helper()
	textOnly := router.Decision{Provider: providers.ProviderFireworks, Model: "z-ai/glm-5.1"}
	visionDecision := router.Decision{Provider: providers.ProviderOpenRouter, Model: "xiaomi/mimo-v2.6-pro"}
	clients := map[string]providers.Client{
		textOnly.Provider:       primary,
		visionDecision.Provider: vision,
	}
	keyed := map[string]struct{}{textOnly.Provider: {}, visionDecision.Provider: {}}
	scorer := &autoImageRouter{choices: []router.Decision{textOnly, visionDecision}}
	return newAutoTransientHarness(t, scorer, clients, keyed, ingress.New(0)), scorer
}

func autoImageCall(t *testing.T, h *autoTransientHarness, surface string, stream bool, ctx context.Context) (*httptest.ResponseRecorder, error) {
	t.Helper()
	return autoImageCallBody(t, h, surface, autoImageRequest(t, surface, stream), ctx)
}

func autoImageCallBody(t *testing.T, h *autoTransientHarness, surface string, body []byte, ctx context.Context) (*httptest.ResponseRecorder, error) {
	t.Helper()
	rec := httptest.NewRecorder()
	path := "/v1/chat/completions"
	if surface == "messages" {
		path = "/v1/messages"
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, nil)
	if surface == "messages" {
		return rec, h.svc.ProxyMessages(ctx, body, rec, req)
	}
	return rec, h.svc.ProxyOpenAIChatCompletion(ctx, body, rec, req)
}

// autoImageCallBounded runs a turn and fails the test when the walk does not
// terminate: a repeated route must never keep a turn alive forever.
func autoImageCallBounded(t *testing.T, h *autoTransientHarness, surface string, stream bool, ctx context.Context, limit time.Duration) (*httptest.ResponseRecorder, error) {
	t.Helper()
	body := autoImageRequest(t, surface, stream)
	type outcome struct {
		rec *httptest.ResponseRecorder
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		rec, err := autoImageCallBody(t, h, surface, body, ctx)
		done <- outcome{rec: rec, err: err}
	}()
	select {
	case got := <-done:
		return got.rec, got.err
	case <-time.After(limit):
		t.Fatalf("the Auto walk did not terminate within %s", limit)
		return nil, nil
	}
}

// The Auto walk answers a vision request from a route that can actually see:
// the image bytes and the tool definitions survive the retry, the answer comes
// from the pixels, and no route ever invents an answer it could not observe.
func TestProxyAutoImageRetryServesVisionRouteWithIntactImage(t *testing.T) {
	want := autoImagePalette[0]
	for _, surface := range []string{"chat", "messages"} {
		for _, stream := range []bool{false, true} {
			t.Run(surface+map[bool]string{false: "/json", true: "/stream"}[stream], func(t *testing.T) {
				primary := &autoImageFake{visionModels: nil}
				vision := &autoImageFake{visionModels: []string{"xiaomi/mimo-v2.6-pro"}}
				h, _ := autoImageHarness(t, primary, vision)

				rec, err := autoImageCall(t, h, surface, stream, h.ctx)
				require.NoError(t, err)
				assert.Equal(t, http.StatusOK, rec.Code)

				primaryBodies, _ := primary.seen()
				assert.NotEmpty(t, primaryBodies,
					"the turn must start on a route that refuses the image")

				bodies, requests := vision.seen()
				require.NotEmpty(t, bodies, "the vision route must be attempted")
				assert.Contains(t, requests, "xiaomi/mimo-v2.6-pro", "the retry must run on a vision-capable model")
				for _, body := range bodies {
					urls := autoImageDataURLs(body)
					require.Len(t, urls, 1, "the retry must carry exactly one image")
					assert.Contains(t, urls[0], base64.StdEncoding.EncodeToString(autoImageSyntheticPNG(t, want.rgb)),
						"the image bytes must reach the retry route byte-for-byte")
					assert.Equal(t, []string{"report_color"}, autoImageToolsInBody(body),
						"the tool definitions must survive the retry")
					assert.NotContains(t, string(body), want.name,
						"the prompt must not contain the answer")
				}
				assert.Contains(t, rec.Body.String(), want.name,
					"the answer must come from the decoded pixels")
				debits := h.repo.recordedDebits()
				require.Len(t, debits, 1, "the served turn is accounted exactly once")
				assert.Equal(t, "xiaomi/mimo-v2.6-pro", debits[0].RouterModel)
			})
		}
	}
}

// A refusal that arrives after the answer bytes were committed is the end of
// the turn: the walk must not replay the image on another route and must not
// hand the caller an answer nobody produced.
func TestProxyAutoImageRetryNeverReplaysAfterCommittedOutput(t *testing.T) {
	for _, surface := range []string{"chat", "messages"} {
		t.Run(surface, func(t *testing.T) {
			primary := &autoImageFake{partial: true, answer: "The square is teal.", visionModels: []string{"z-ai/glm-5.1"}}
			vision := &autoImageFake{}
			h, _ := autoImageHarness(t, primary, vision)

			rec, _ := autoImageCall(t, h, surface, true, h.ctx)
			assert.Positive(t, rec.Body.Len(), "the partial answer reached the caller before the break")
			bodies, _ := vision.seen()
			assert.Empty(t, bodies, "a committed answer must not be replayed on another route")
			assert.Empty(t, h.repo.recordedDebits(), "a cut-off turn is not billed as served")
		})
	}
}

// When every route refuses the image, the caller gets the refusal and not an
// invented answer.
func TestProxyAutoImageRetryAllRoutesUnavailableNeverInventsAnswer(t *testing.T) {
	// A refusal on the vision route is transient, so the Auto retry window runs
	// until its budget ends. Keep the window short for the test.
	original := dispatch.AutoRetryBudget()
	dispatch.SetAutoRetryBudget(150 * time.Millisecond)
	t.Cleanup(func() { dispatch.SetAutoRetryBudget(original) })
	for _, surface := range []string{"chat", "messages"} {
		t.Run(surface, func(t *testing.T) {
			primary := &autoImageFake{}
			vision := &autoImageFake{visionModels: []string{"xiaomi/mimo-v2.6-pro"}, unavailable: true}
			h, _ := autoImageHarness(t, primary, vision)

			rec, err := autoImageCallBounded(t, h, surface, true, h.ctx, 20*time.Second)
			require.Error(t, err)
			assert.ErrorIs(t, err, dispatch.ErrAllCandidatesFailed)
			for _, entry := range autoImagePalette {
				assert.NotContains(t, rec.Body.String(), entry.name,
					"a refused image turn must not answer with a colour nobody observed")
			}
			bodies, _ := vision.seen()
			assert.NotEmpty(t, bodies, "the vision route must be tried before the turn gives up")
			assert.Empty(t, h.repo.recordedDebits())
		})
	}
}

// A cancelled turn stops the walk: the image must not be replayed on another
// route once the caller is gone.
func TestProxyAutoImageRetryStopsAtCancellation(t *testing.T) {
	for _, surface := range []string{"chat", "messages"} {
		t.Run(surface, func(t *testing.T) {
			primary := &autoImageFake{}
			vision := &autoImageFake{visionModels: []string{"xiaomi/mimo-v2.6-pro"}}
			h, _ := autoImageHarness(t, primary, vision)
			ctx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			primary.cancel = cancel

			_, _ = autoImageCall(t, h, surface, true, ctx)
			bodies, _ := vision.seen()
			assert.Empty(t, bodies, "cancellation must stop the image walk")
		})
	}
}
