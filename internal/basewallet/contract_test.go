package basewallet

import (
	"encoding/json"
	"fmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestContractProofChecksChainTargetAndResponse(t *testing.T) {
	const addr = "0x1111111111111111111111111111111111111111"
	const magic = "0x1626ba7e"
	chain := "0x2105"
	result := magic + strings.Repeat("0", 56)
	calls := 0
	rpc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string
			Params []json.RawMessage
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		reply := chain
		if request.Method != "eth_chainId" {
			calls++
			assert.Equal(t, "eth_call", request.Method)
			var arg struct{ To, Data string }
			assert.NoError(t, json.Unmarshal(request.Params[0], &arg))
			assert.Equal(t, addr, arg.To)
			assert.Equal(t, magic+strings.Repeat("0", 64)+fmt.Sprintf("%064x%064x", 64, 3)+"010203"+strings.Repeat("0", 58), arg.Data)
			reply = result
		}
		_, _ = fmt.Fprintf(w, `{"id":1,"jsonrpc":"2.0","result":%q}`, reply)
	}))
	defer rpc.Close()
	v := New(rpc.URL, rpc.Client())
	check := func() bool {
		ok, _ := v.ValidSignature(t.Context(), addr, make([]byte, 32), []byte{1, 2, 3})
		return ok
	}
	require.True(t, check())
	result = "0xffffffff" + strings.Repeat("0", 56)
	require.False(t, check())
	chain = "0x1"
	result = magic + strings.Repeat("0", 56)
	require.False(t, check())
	require.Equal(t, 2, calls)
}
