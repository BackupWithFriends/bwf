//go:build netsim

package netsim

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

// helperMain runs a helper mode and returns the exit code. It is invoked as
// "ip netns exec NS <test binary>" with envHelper set, so that it runs inside
// a router namespace.
func helperMain(mode string) int {
	switch mode {
	case "flushct":
		if err := flushConntrack(); err != nil {
			fmt.Fprintln(os.Stderr, "flushct:", err)
			return 1
		}
		return 0
	case "udpsend":
		// BWF_NETSIM_ARGS="dst1 dst2 ...": send one datagram from UDP port
		// 41820 to each destination.
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: boxPort})
		if err != nil {
			fmt.Fprintln(os.Stderr, "udpsend:", err)
			return 1
		}
		for _, d := range strings.Fields(os.Getenv("BWF_NETSIM_ARGS")) {
			ua, err := net.ResolveUDPAddr("udp4", d)
			if err == nil {
				_, err = c.WriteToUDP([]byte("netsim"), ua)
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "udpsend:", err)
				return 1
			}
		}
		return 0
	case "udplisten":
		// Listen on UDP 41820 for 3 s; print the first datagram's source.
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: boxPort})
		if err != nil {
			fmt.Fprintln(os.Stderr, "udplisten:", err)
			return 1
		}
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 64)
		_, from, err := c.ReadFromUDP(buf)
		if err != nil {
			fmt.Fprintln(os.Stderr, "udplisten:", err)
			return 1
		}
		fmt.Println(from)
		return 0
	}
	fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
	return 2
}

// flushConntrack deletes every conntrack entry in the current network
// namespace, like "conntrack -F", with one nfnetlink message
// (NFNL_SUBSYS_CTNETLINK, IPCTNL_MSG_CT_DELETE, no filter, any family).
func flushConntrack() error {
	const (
		netlinkNetfilter = 12
		subsysCtnetlink  = 1
		msgCtDelete      = 2
		nlmRequest       = 0x1
		nlmAck           = 0x4
	)
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, netlinkNetfilter)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	// nlmsghdr (16 bytes) followed by nfgenmsg (family, version, res_id).
	msg := make([]byte, 20)
	binary.NativeEndian.PutUint32(msg[0:], 20)
	binary.NativeEndian.PutUint16(msg[4:], subsysCtnetlink<<8|msgCtDelete)
	binary.NativeEndian.PutUint16(msg[6:], nlmRequest|nlmAck)
	binary.NativeEndian.PutUint32(msg[8:], 1) // sequence
	if err := syscall.Sendto(fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, _, err := syscall.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	if n >= 20 && binary.NativeEndian.Uint16(buf[4:]) == syscall.NLMSG_ERROR {
		if e := int32(binary.NativeEndian.Uint32(buf[16:])); e != 0 {
			return syscall.Errno(-e)
		}
	}
	return nil
}
