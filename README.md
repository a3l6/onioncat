# onioncat

Like Tailcat, but with Tor.

## Onioncat CLI
Not implemented yet.

## Golang API
You can access everything the CLI can do from the Go api.

A basic usage is provided below. More detailed documentation will be provided later.

Server:
```go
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
```

Client:
```go
package main

import (
	"context"
	"io"
	"log"
	"os"

	"git.emilio-mendoza.com/emiliomendoza/onioncat/onioncat"
)

func main() {
	cl := onioncat.NewClient(onioncat.Addr(os.Args[1]))
	defer cl.Close()
	c, err := cl.DialTCPPort(context.Background(), 80)
	if err != nil {
		log.Fatal(err)
	}
	io.Copy(os.Stdout, c)

}
```

```bash
$ ./client ocamFwWCAWf933BLELdzd3RkHiOufJ...
hello from port 80
```
