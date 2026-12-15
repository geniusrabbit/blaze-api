package mcpkit

import (
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/prometheus/client_golang/prometheus"
)

type sdkTokenInfo = sdkauth.TokenInfo

type metrics struct {
	calls    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func newMetrics(registerer prometheus.Registerer) *metrics {
	if registerer == nil {
		return nil
	}
	collected := &metrics{
		calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_tool_calls_total",
			Help: "MCP tool calls by tool and outcome (ok or an error code).",
		}, []string{"tool", "outcome"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "mcp_tool_call_duration_seconds",
			Help:    "Duration of MCP tool calls.",
			Buckets: prometheus.DefBuckets,
		}, []string{"tool"}),
	}
	registerer.MustRegister(collected.calls, collected.duration)
	return collected
}

func (collected *metrics) observe(tool, outcome string, duration time.Duration) {
	if collected == nil {
		return
	}
	collected.calls.WithLabelValues(tool, outcome).Inc()
	collected.duration.WithLabelValues(tool).Observe(duration.Seconds())
}
