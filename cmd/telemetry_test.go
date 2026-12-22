package cmd_test

import (
	"context"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/lesomnus/otx"
	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"

	"github.com/lesomnus/levyan/cmd"
)

// collector is an OTLP receiver, keeping what each record says and what each
// span is called.
type collector struct {
	logspb.UnimplementedLogsServiceServer
	at string

	mu   sync.Mutex
	logs []string
	span []string
}

type spans struct {
	tracepb.UnimplementedTraceServiceServer
	*collector
}

func (c *collector) Export(_ context.Context, req *logspb.ExportLogsServiceRequest) (*logspb.ExportLogsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range req.GetResourceLogs() {
		for _, s := range r.GetScopeLogs() {
			for _, v := range s.GetLogRecords() {
				c.logs = append(c.logs, v.GetBody().GetStringValue())
			}
		}
	}

	return &logspb.ExportLogsServiceResponse{}, nil
}

func (c spans) Export(_ context.Context, req *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range req.GetResourceSpans() {
		for _, s := range r.GetScopeSpans() {
			for _, v := range s.GetSpans() {
				c.span = append(c.span, v.GetName())
			}
		}
	}

	return &tracepb.ExportTraceServiceResponse{}, nil
}

// got is what has arrived.
func (c *collector) got() (logs []string, span []string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.logs), slices.Clone(c.span)
}

func collect(t *testing.T) *collector {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	c := &collector{at: l.Addr().String()}
	g := grpc.NewServer()
	logspb.RegisterLogsServiceServer(g, c)
	tracepb.RegisterTraceServiceServer(g, spans{collector: c})
	go g.Serve(l)
	t.Cleanup(g.Stop)

	return c
}

// sending is levyan's telemetry sent to `addr`, as a deployment with a
// collector configures it.
func sending(t *testing.T, addr string, queue string) cmd.Config {
	t.Helper()

	var c cmd.Config
	require.NoError(t, yaml.Unmarshal([]byte(`
exporters:
  otlp:
    endpoint: http://`+addr+`
    sending_queue: `+queue+`
providers:
  logger:
    exporters: [otlp]
  tracer:
    exporters: [otlp]
  meter:
    exporters: [otlp]
`), &c.Otel))

	return c
}

// TestWhatWasSaidLastReachesTheCollector: a record and a span made just before
// the app was told to stop are with the collector once what shuts the
// telemetry down has run -- which it does with the context the signal ended,
// since that is the one the app was started with.
//
// Many times over, because giving a done context to the exporters loses the
// batch or does not by which of two goroutines comes first.
func TestWhatWasSaidLastReachesTheCollector(t *testing.T) {
	for range 20 {
		x := require.New(t)
		at := collect(t)
		c := sending(t, at.at, "{}")

		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ctx, done, err := cmd.Telemetry(ctx, &c)
		x.NoError(err)

		log.From(ctx).InfoContext(ctx, "the last word")
		_, span := otx.From(ctx).Tracer().Start(ctx, "the last call")
		span.End()

		stop()
		done()

		logs, spans := at.got()
		x.Equal([]string{"the last word"}, logs, "the last records were lost")
		x.Equal([]string{"the last call"}, spans, "the last spans were lost")
	}
}

// TestACollectorThatDoesNotAnswerHoldsNoStop: what a collector never answers is
// given up, by when levyan says it is.
func TestACollectorThatDoesNotAnswerHoldsNoStop(t *testing.T) {
	x := require.New(t)

	// It takes a connection and says nothing on it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	defer l.Close()

	// Sent at once, so that one batch is on its way when the stop comes and the
	// other is waiting behind it.
	c := sending(t, l.Addr().String(), "{batch: {flush_timeout: 1ms}}")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ctx, done, err := cmd.Telemetry(ctx, &c)
	x.NoError(err)
	log.From(ctx).InfoContext(ctx, "nobody is listening")
	_, span := otx.From(ctx).Tracer().Start(ctx, "nobody is listening")
	span.End()
	n, err := otx.From(ctx).Meter().Int64Counter("nobody.is.listening")
	x.NoError(err)
	n.Add(ctx, 1)
	conn, err := l.Accept()
	x.NoError(err)
	defer conn.Close()
	log.From(ctx).InfoContext(ctx, "nor to this")
	stop()

	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done()
	}()
	select {
	case <-ended:
	// The five seconds are a busy machine's, and are under the ten that the
	// exporter waits by itself.
	case <-time.After(5 * time.Second):
		x.FailNow("the stop waits on a collector that does not answer")
	}
}
