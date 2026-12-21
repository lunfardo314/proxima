package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// /api/v1/eval evaluates under the library's evaluation rules (call depth, call count and, from library
// upgrade 7, strict encoding). selectCaseByIndex(0xff, 0x01) is empty under the strict rule and 0xff
// without any rules, so the result tells whether the rules applied.
func TestEvalAppliesEngineRules(t *testing.T) {
	require.True(t, ledger.L(base.MaxSlot).HasUpgrade7(), "the test genesis folds upgrade 7, the strict rule applies")

	body, err := json.Marshal(api.EvalRequest{Sources: []string{"selectCaseByIndex(0xff, 0x01)"}})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, api.PathEval, bytes.NewReader(body))
	w := httptest.NewRecorder()
	(&server{}).eval(w, req)

	data, err := io.ReadAll(w.Result().Body)
	require.NoError(t, err)
	var out api.EvalResponse
	require.NoError(t, json.Unmarshal(data, &out))
	require.Len(t, out.Results, 1)
	require.Empty(t, out.Results[0].Error)
	require.Empty(t, out.Results[0].Value, "evaluated without the library's rules (result %q instead of empty)", out.Results[0].Value)
}

// hashTerm builds about 975 KiB of hash input from about 440 characters of source.
func hashTerm() string {
	x := "repeat(repeat(0xaa,255),255)"
	parts := make([]string, 15)
	for i := range parts {
		parts[i] = x
	}
	return "blake2b(" + strings.Join(parts, ",") + ")"
}

// costlySource is 15 hash terms (concat takes at most 15 arguments), within the per-source limits.
func costlySource() string {
	terms := make([]string, 15)
	for i := range terms {
		terms[i] = hashTerm()
	}
	return "concat(" + strings.Join(terms, ",") + ")"
}

// Each source of an /api/v1/eval request is bounded, and so is the request body, and the sources of
// one request together stay within the per-source limit: the costliest request the handler accepts,
// and one filling the whole body, both finish within a second.
func TestEvalRequestCostBounded(t *testing.T) {
	src := costlySource()
	require.NoError(t, checkSourceShape(src), "every source is within the handler's limits")

	for _, n := range []int{(maxTxUploadSize - 1024) / (len(src) + 3), maxSourceSize / len(src)} {
		sources := make([]string, n)
		for i := range sources {
			sources[i] = src
		}
		body, err := json.Marshal(api.EvalRequest{Sources: sources})
		require.NoError(t, err)
		require.Less(t, len(body), maxTxUploadSize)

		srv := &server{}
		done := make(chan struct{})
		start := time.Now()
		go func() {
			req := httptest.NewRequest(http.MethodPost, api.PathEval, bytes.NewReader(body))
			srv.eval(httptest.NewRecorder(), req)
			close(done)
		}()
		select {
		case <-done:
			t.Logf("%d sources of %d bytes: request done after %v", n, len(src), time.Since(start))
		case <-time.After(time.Second):
			t.Fatalf("one /eval request (%d KiB, %d sources) still running after 1 s", len(body)/1024, n)
		}
	}
}

// evalRequest posts the sources to the /eval handler and returns the response body.
func evalRequest(t *testing.T, sources []string) []byte {
	body, err := json.Marshal(api.EvalRequest{Sources: sources})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	(&server{}).eval(w, httptest.NewRequest(http.MethodPost, api.PathEval, bytes.NewReader(body)))
	return w.Body.Bytes()
}

// A short formula can evaluate to 64 KiB, so the results of one request are bounded together, and so
// is the number of its sources, empty ones included. A few large results still pass.
func TestEvalResponseBounded(t *testing.T) {
	const large = "repeat(repeat(0xaa,255),255)"
	many := func(src string, n int) []string {
		ret := make([]string, n)
		for i := range ret {
			ret[i] = src
		}
		return ret
	}
	var out api.EvalResponse
	require.NoError(t, json.Unmarshal(evalRequest(t, many(large, 10)), &out))
	require.Len(t, out.Results, 10)
	require.Len(t, out.Results[9].Value, 2*255*255)

	resp := evalRequest(t, many(large, 500))
	require.Contains(t, string(resp), "total result size exceeds limit")
	require.Less(t, len(resp), 1000)

	require.Contains(t, string(evalRequest(t, many("", maxEvalSources+1))), "number of sources")
}

// Parentheses in a comment nest nothing for the compiler, so they must not lower the nesting counted:
// a closing one in the comment of every line would hide any depth. Balanced commented source passes.
func TestCheckSourceShapeComments(t *testing.T) {
	n := maxSourceNesting + 1
	deep := strings.Repeat("not( // )\n", n) + "0x01" + strings.Repeat(")", n)
	require.ErrorContains(t, checkSourceShape(deep), "nesting")
	require.ErrorContains(t, checkSourceShape("// "+strings.Repeat(")", n)+"\n"+strings.Repeat("not(", n)+"0x01"+strings.Repeat(")", n)), "nesting")
	require.ErrorContains(t, checkSourceShape(")not(0x01"), "unbalanced")

	require.NoError(t, checkSourceShape("not( // first (of two\n0x01) // done )"))
}
