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
  chessdb serve [-data DIR] [-addr HOST:PORT] [-tls-cert FILE -tls-key FILE]
  chessdb token issue [-data DIR] PROJECT    (replaces the project's earlier token)
  chessdb token revoke [-data DIR] PROJECT
  chessdb backup [-data DIR] NEW_DIR`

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
	if command == "token" && len(args) > 0 {
		command, args = command+" "+args[0], args[1:]
	}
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
		addr := flags.String("addr", "127.0.0.1:8080", "")
		cert := flags.String("tls-cert", "", "")
		key := flags.String("tls-key", "", "")
		flags.Parse(args)
		if flags.NArg() != 0 {
			return errors.New(usage)
		}
		return serve(*data, *addr, *cert, *key)
	case "token issue", "token revoke", "backup":
		data := flags.String("data", "data", "")
		flags.Parse(args)
		if flags.NArg() != 1 {
			return errors.New(usage)
		}
		return manage(command, *data, flags.Arg(0))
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

// check reports whether a PGN from any source parses, and whether it holds a Chess_DB value.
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
		fmt.Fprintf(out, "Chess_DB value: no (%v)\n", err)
	} else {
		fmt.Fprintf(out, "Chess_DB value: yes, %d bytes\n", len(value))
	}
	return nil
}

func manage(command, data, arg string) error {
	if command != "token issue" {
		// Opening would create an empty index and hide a mistyped directory.
		if _, err := os.Stat(filepath.Join(data, "index.db")); err != nil {
			return err
		}
	}
	store, err := server.Open(data)
	if err != nil {
		return err
	}
	defer store.Close()
	switch command {
	case "token issue":
		token, err := store.IssueToken(arg)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "Shown once. Any earlier token for this project no longer works.")
		fmt.Println(token)
		return nil
	case "token revoke":
		return store.RevokeToken(arg)
	default:
		return store.Backup(arg)
	}
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func serve(data, addr, cert, key string) error {
	if (cert == "") != (key == "") {
		return errors.New("set both -tls-cert and -tls-key")
	}
	if cert == "" && !isLoopback(addr) {
		return fmt.Errorf("%s is not a localhost address: HTTPS is required, set -tls-cert and -tls-key", addr)
	}
	store, err := server.Open(data)
	if err != nil {
		return err
	}
	defer store.Close()
	srv := &http.Server{
		Addr:              addr,
		Handler:           server.NewHandler(store),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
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
	if cert == "" {
		log.Printf("listening on http://%s", listener.Addr())
		err = srv.Serve(listener)
	} else {
		log.Printf("listening on https://%s", listener.Addr())
		err = srv.ServeTLS(listener, cert, key)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}
