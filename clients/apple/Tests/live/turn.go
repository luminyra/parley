//go:build ignore

// 测试用的本机 TURN，只在回环地址上转发。
package main

import (
	"fmt"
	"net"
	"os"

	"github.com/pion/turn/v5"
)

func main() {
	sock, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		panic(e)
	}
	_, e = turn.NewServer(turn.ServerConfig{Realm: "local.test", AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
		return "probe", turn.GenerateAuthKey("probe", "local.test", os.Getenv("PARLEY_TURN_PASSWORD")), a.Username == "probe"
	}, PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: sock, RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{RelayAddress: net.IPv4(127, 0, 0, 1), Address: "127.0.0.1"}, PermissionHandler: func(_ net.Addr, ip net.IP) bool { return ip.IsLoopback() || ip.IsPrivate() }}}})
	if e != nil {
		panic(e)
	}
	fmt.Printf("turn:%s?transport=udp\n", sock.LocalAddr())
	select {}
}
