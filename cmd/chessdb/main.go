// Command chessdb encodes files as chess games and serves them as a key-value store.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
	"github.com/SayanNnd/Chess-DB/internal/server"
)

const usage = `Usage:
  chessdb encode FILE GAMES.pgn
  chessdb decode GAMES.pgn FILE
  chessdb check GAMES.pgn                    (checks that any PGN parses; stores nothing)
  chessdb serve [-data DIR] [-addr HOST:PORT] [-lichess URL]
  chessdb backup [-data DIR] NEW_DIR`

const lichessURL = "https://lichess.org"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "chessdb:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	switch command {
	case "encode", "decode":
		flags.Parse(args)
		if flags.NArg() != 2 {
			return errors.New(usage)
		}
		return convert(command, flags.Arg(0), flags.Arg(1))
	case "check":
		flags.Parse(args)
		if flags.NArg() != 1 {
			return errors.New(usage)
		}
		return check(flags.Arg(0), os.Stdout)
	case "serve":
		data := flags.String("data", "data", "")
		addr := flags.String("addr", "127.0.0.1:8347", "")
		lichess := flags.String("lichess", lichessURL, "")
		flags.Parse(args)
		if flags.NArg() != 0 {
			return errors.New(usage)
		}
		return serve(*data, *addr, *lichess)
	case "backup":
		data := flags.String("data", "data", "")
		flags.Parse(args)
		if flags.NArg() != 1 {
			return errors.New(usage)
		}
		return backup(*data, flags.Arg(0))
	}
	return errors.New(usage)
}

func convert(command, in, out string) error {
	input, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	var output []byte
	if command == "encode" {
		games, err := codec.Encode(input)
		if err != nil {
			return err
		}
		output = []byte(codec.Join(games))
	} else if output, err = codec.Decode(string(input)); err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(output)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(out)
	}
	return err
}

// check reports whether a PGN from any source parses, and whether it holds a Chess-DB value.
func check(in string, out io.Writer) error {
	input, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	games, err := codec.Parse(string(input))
	if err != nil {
		return err
	}
	halfMoves := 0
	for _, g := range games {
		halfMoves += len(g.Moves())
	}
	fmt.Fprintf(out, "parsed: %d game(s), %d half-moves, all legal\n", len(games), halfMoves)
	if value, err := codec.Decode(string(input)); err != nil {
		fmt.Fprintf(out, "Chess-DB value: no (%v)\n", err)
	} else {
		fmt.Fprintf(out, "Chess-DB value: yes, %d bytes\n", len(value))
	}
	return nil
}

func backup(data, dest string) error {
	// Opening would create an empty index and hide a mistyped directory.
	if _, err := os.Stat(filepath.Join(data, "index.db")); err != nil {
		return err
	}
	store, err := server.Open(data, lichessURL)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.Backup(dest)
}

func serve(data, addr, lichess string) error {
	if !server.IsLoopback(addr) {
		return fmt.Errorf("%s is not a localhost address: there is no login, so only this computer may connect", addr)
	}
	// Listen first, so a second server cannot upgrade an index still in use.
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	store, err := server.Open(data, lichess)
	if err != nil {
		return err
	}
	defer store.Close()
	srv := &http.Server{
		Handler:           server.NewHandler(store),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		timeout, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		done <- srv.Shutdown(timeout)
	}()
	log.Printf("listening on http://%s", listener.Addr())
	err = srv.Serve(listener)
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}
