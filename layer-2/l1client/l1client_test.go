package l1client

import (
	"testing"
	"time"
)

func TestNewL1ClientUsesConfiguredRequestTimeout(t *testing.T) {
	t.Setenv("L1_REQUEST_TIMEOUT", "2m")
	client := NewL1Client("http://l1-node0:5000", "shard-a", "l2-node-a")
	if client.httpClient.Timeout != 2*time.Minute {
		t.Fatalf("L1 HTTP timeout = %s, want 2m", client.httpClient.Timeout)
	}
}

func TestNewL1ClientUsesDefaultForInvalidRequestTimeout(t *testing.T) {
	t.Setenv("L1_REQUEST_TIMEOUT", "invalid")
	client := NewL1Client("http://l1-node0:5000", "shard-a", "l2-node-a")
	if client.httpClient.Timeout != 30*time.Second {
		t.Fatalf("L1 HTTP timeout = %s, want 30s", client.httpClient.Timeout)
	}
}
