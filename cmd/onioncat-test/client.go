package main

import (
	"context"
	"io"
	"log"
	"os"

	"git.emilio-mendoza.com/emiliomendoza/onioncat/onioncat"
)

func main() {
	cl := onioncat.NewClient(onioncat.Addr("ocAT9d8TSwPmaGZwDzS1at3QU5Fa0cyM_mnz4mLmPTs2SAanR6cnhmZnI1aDI3NG94cWJsM2RxbTJvazNmd2Z6ZGRocXlpZmx4eXlzc3R1NXIycGhyYmJvcWQ"))
	defer cl.Close()
	c, err := cl.DialTCPPort(context.Background(), 80)
	if err != nil {
		log.Fatal(err)
	}
	io.Copy(os.Stdout, c)

}
