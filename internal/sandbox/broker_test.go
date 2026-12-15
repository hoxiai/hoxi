package sandbox

import (
	"net"
	"strings"
	"testing"
)

func TestBrokerPortIsNarrowAndOnlyForIsolatedPartitions(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, _, err := WrapBrokeredExec(NetworkAllow, 0, ln, "", "", "", "", nil); err == nil {
		t.Fatal("brokers must not use an open network")
	}
	if _, _, err := WrapBrokeredExec(NetworkDeny, 0, nil, "", "", "", "", nil); err == nil {
		t.Fatal("missing broker")
	}
	p := Profile{Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: "/tmp/fixture", Kind: PathSubtree}}},
		Network: NetworkProfile{Mode: NetworkDeny}, partition: &partitionView{root: "/tmp/stores", leaf: "/tmp/stores/demo", listenPort: 10001, brokerPort: 10002}}
	text, err := ProfileText(p)
	if err != nil || !strings.Contains(text, `(allow network-outbound (remote tcp "localhost:10002"))`) ||
		!strings.Contains(text, `(deny network-outbound`) || strings.Contains(text, `(allow network-outbound)`) || strings.Contains(text, `"localhost:*"`) {
		t.Fatalf("unexpected broker profile: %v\n%s", err, text)
	}
	for _, port := range []int{-1, 10001, 65536} {
		p.partition.brokerPort = port
		if _, err := ProfileText(p); err == nil {
			t.Errorf("accepted invalid broker %d", port)
		}
	}
}
