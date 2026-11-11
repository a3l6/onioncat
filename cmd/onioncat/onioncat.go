package main

import (
	"fmt"
	"log"
	"net"

	"git.emilio-mendoza.com/emiliomendoza/onioncat/onioncat"
)

func main() {
	s := &onioncat.Server{
		OnTCP: func(port uint16) (handler func(net.Conn)) {
			return func(c net.Conn) {
				fmt.Fprintf(c, "hello from port %v\n", port)
				c.Close()
			}
		},
	}

	if err := s.Start(); err != nil {
		log.Fatal(err)
	}

	fmt.Println(s.OnionAddr())
	select {}
}
