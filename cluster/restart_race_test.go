package cluster

import (
	"testing"
	"time"

	"github.com/caiflower/common-tools/pkg/logger"
	"github.com/stretchr/testify/require"
)

// TestClusterRestartNoDataRace guards repeated Close/Start of one Cluster against data races; run with -race.
func TestClusterRestartNoDataRace(t *testing.T) {
	cfg := Config{
		Mode:    modeCluster,
		Timeout: 600 * time.Millisecond,
		Enable:  "true",
	}
	cfg.Nodes = append(cfg.Nodes, &struct {
		Name  string
		IP    string
		Port  int
		Local bool
	}{Name: "restart-node", IP: "127.0.0.1", Port: freeTCPPorts(1)[0], Local: true})

	c, err := NewClusterWithArgs(cfg, WithLogger(logger.NewLogger(&logger.Config{Level: "FATAL"})))
	require.NoError(t, err)
	t.Cleanup(c.Close)

	for i := 0; i < 15; i++ {
		require.NoError(t, c.Start(), "start #%d", i)
		time.Sleep(time.Duration(5+i%4*10) * time.Millisecond)
		c.Close()
	}
}
