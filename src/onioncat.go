package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/cretz/bine/tor"
)

func main() {
	ctx := context.Background()

	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	fmt.Println("")

	t, err := tor.Start(ctx, &tor.StartConf{DataDir: "/Users/emiliomendoza/programming/projects/onioncat/datadir"})
	if err != nil {
		return err
	}
	defer t.Close()

	// server
	listenctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	onion, err := t.Listen(listenctx, &tor.ListenConf{Version3: true, RemotePorts: []int{9999}})
	if err != nil {
		return err
	}
	fmt.Println(onion.ID + ".onion") // this is your "address"
	conn, err := onion.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()

	_, err = io.Copy(os.Stdout, conn)
	return err

}
