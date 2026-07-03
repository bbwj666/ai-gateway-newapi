package service

import (
	"net/http/httptest"
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGenerateTextOtherInfoIncludesUpstreamTiming(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)

	start := time.Unix(100, 0)
	relayInfo := &relaycommon.RelayInfo{
		StartTime:                  start,
		FirstResponseTime:          start.Add(1500 * time.Millisecond),
		UpstreamRequestStartTime:   start.Add(200 * time.Millisecond),
		UpstreamResponseHeaderTime: start.Add(900 * time.Millisecond),
		ChannelMeta:                &relaycommon.ChannelMeta{},
	}

	other := GenerateTextOtherInfo(ctx, relayInfo, 1, 1, 1, 0, 0, -1, -1)

	timing, ok := other["upstream_timing"].(map[string]interface{})
	require.True(t, ok)
	require.EqualValues(t, 200, timing["request_start_ms"])
	require.EqualValues(t, 900, timing["response_header_ms"])
	require.EqualValues(t, 700, timing["round_trip_ms"])
	require.EqualValues(t, 1500, other["frt"])
}

func TestGenerateTextOtherInfoIncludesUpstreamHTTPTrace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)

	start := time.Unix(100, 0)
	relayInfo := &relaycommon.RelayInfo{
		StartTime:                  start,
		FirstResponseTime:          start.Add(1500 * time.Millisecond),
		UpstreamRequestStartTime:   start.Add(200 * time.Millisecond),
		UpstreamResponseHeaderTime: start.Add(900 * time.Millisecond),
		UpstreamHTTPTrace: relaycommon.UpstreamHTTPTraceInfo{
			GetConnTime:              start.Add(210 * time.Millisecond),
			GotConnTime:              start.Add(220 * time.Millisecond),
			WroteHeadersTime:         start.Add(230 * time.Millisecond),
			WroteRequestTime:         start.Add(260 * time.Millisecond),
			GotFirstResponseByteTime: start.Add(880 * time.Millisecond),
		},
		ChannelMeta: &relaycommon.ChannelMeta{},
	}

	other := GenerateTextOtherInfo(ctx, relayInfo, 1, 1, 1, 0, 0, -1, -1)

	trace, ok := other["upstream_http_trace"].(map[string]interface{})
	require.True(t, ok)
	require.EqualValues(t, 210, trace["get_conn_ms"])
	require.EqualValues(t, 220, trace["got_conn_ms"])
	require.EqualValues(t, 230, trace["wrote_headers_ms"])
	require.EqualValues(t, 260, trace["wrote_request_ms"])
	require.EqualValues(t, 880, trace["got_first_response_byte_ms"])
	require.EqualValues(t, 60, trace["request_write_ms"])
	require.EqualValues(t, 620, trace["first_byte_after_write_ms"])
	require.EqualValues(t, 680, trace["first_byte_round_trip_ms"])
}
