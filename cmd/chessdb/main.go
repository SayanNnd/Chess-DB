// Command chessdb keeps SQL databases and files as chess games on Lichess.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SayanNnd/Chess-DB/codec"
	"github.com/SayanNnd/Chess-DB/internal/server"
)

const defaultAddr = "127.0.0.1:8347"

const usage = `Usage:
  chessdb                                    (starts the server and opens the browser)
  chessdb serve [-data DIR] [-addr HOST:PORT] [-hosted]
  chessdb encode FILE GAMES.pgn
  chessdb decode GAMES.pgn FILE
  chessdb check GAMES.pgn                    (checks that any PGN parses; stores nothing)
  chessdb backup [-data DIR] NEW_DIR
  chessdb restore-index BACKUP_DIR           (loads a backup into an empty DATABASE_URL index)
  chessdb admin [-data DIR] users | pause | resume | suspend USER | unsuspend USER

Settings for limits, hosted mode and staging come from the environment, see docs/hosting.md.`

func main() {
	args := os.Args[1:]
	if err := run(args); err != nil {
		fmt.Fprintln(os.Stderr, "chessdb:", err)
		if len(args) == 0 {
			// Started with a double click, the window would close before anyone reads this.
			fmt.Fprint(os.Stderr, "Press Enter to close.")
			fmt.Scanln()
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return serve("data", defaultAddr, false, true)
	}
	command, args := args[0], args[1:]
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	data := "data"
	if command == "serve" || command == "backup" || command == "admin" {
		flags.StringVar(&data, "data", data, "")
	}
	wrong := errors.New(usage)
	switch command {
	case "encode", "decode":
		flags.Parse(args)
		if flags.NArg() != 2 {
			return wrong
		}
		return convert(command, flags.Arg(0), flags.Arg(1))
	case "check":
		flags.Parse(args)
		if flags.NArg() != 1 {
			return wrong
		}
		return check(flags.Arg(0), os.Stdout)
	case "serve":
		addr := flags.String("addr", defaultAddr, "")
		hosted := flags.Bool("hosted", false, "")
		flags.Parse(args)
		if flags.NArg() != 0 {
			return wrong
		}
		return serve(data, *addr, *hosted, false)
	case "backup":
		flags.Parse(args)
		if flags.NArg() != 1 {
			return wrong
		}
		store, err := existing(data)
		if err != nil {
			return err
		}
		defer store.Close()
		return store.Backup(flags.Arg(0))
	case "restore-index":
		flags.Parse(args)
		if flags.NArg() != 1 {
			return wrong
		}
		return server.RestorePostgresIndex(flags.Arg(0), os.Getenv("DATABASE_URL"), stagingConfig())
	case "admin":
		flags.Parse(args)
		store, err := existing(data)
		if err != nil {
			return err
		}
		defer store.Close()
		switch strings.Join(flags.Args(), " ") {
		case "users":
			lines, err := store.Users()
			for _, line := range lines {
				fmt.Println(line)
			}
			return err
		case "pause":
			return store.Pause(true)
		case "resume":
			return store.Pause(false)
		}
		if what := flags.Arg(0); flags.NArg() == 2 && (what == "suspend" || what == "unsuspend") {
			return store.Suspend(flags.Arg(1), what == "suspend")
		}
	}
	return wrong
}

func convert(command, in, out string) error {
	input, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	var output []byte
	if command == "encode" {
		games := codec.Encode(input)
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
		halfMoves += len(g.Moves)
	}
	fmt.Fprintf(out, "parsed: %d game(s), %d half-moves, all legal\n", len(games), halfMoves)
	if value, err := codec.Decode(string(input)); err != nil {
		fmt.Fprintf(out, "Chess-DB value: no (%v)\n", err)
	} else {
		fmt.Fprintf(out, "Chess-DB value: yes, %d bytes\n", len(value))
	}
	return nil
}

// existing opens the index of a server that has run before. It must not create
// an empty one and so hide a mistyped folder.
func existing(data string) (*server.Store, error) {
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		return server.OpenOperatorIndex("", databaseURL)
	}
	if _, err := os.Stat(filepath.Join(data, "index.db")); err != nil {
		return nil, err
	}
	return server.OpenIndex(data)
}

func stagingConfig() server.S3Config {
	return server.S3Config{
		Endpoint: os.Getenv("CHESSDB_S3_ENDPOINT"), Region: os.Getenv("CHESSDB_S3_REGION"), Bucket: os.Getenv("CHESSDB_S3_BUCKET"),
		KeyID: os.Getenv("CHESSDB_S3_KEY_ID"), Secret: os.Getenv("CHESSDB_S3_SECRET"),
	}
}

// config reads the settings from the environment.
func config(data string, hosted bool) (server.Config, error) {
	c := server.Config{Dir: data, LichessURL: "https://lichess.org", Limits: server.DefaultLimits, S3: stagingConfig(),
		DatabaseURL: os.Getenv("DATABASE_URL"), ProxyHost: os.Getenv("CHESSDB_PROXY_HOST")}
	if url := os.Getenv("CHESSDB_LICHESS_URL"); url != "" {
		c.LichessURL = url
	}
	for name, limit := range map[string]*int{
		"CHESSDB_GAMES_PER_USER": &c.Limits.UserGames, "CHESSDB_GAMES_PER_SERVER": &c.Limits.ServerGames,
		"CHESSDB_STORAGES": &c.Limits.Storages, "CHESSDB_REQUESTS": &c.Limits.Requests,
	} {
		if text := os.Getenv(name); text != "" {
			n, err := strconv.Atoi(text)
			if err != nil {
				return c, fmt.Errorf("%s must be a number", name)
			}
			*limit = n
		}
	}
	if text := os.Getenv("CHESSDB_ACCOUNT_BYTES"); text != "" {
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return c, errors.New("CHESSDB_ACCOUNT_BYTES must be a number")
		}
		c.Limits.AccountBytes = n
	}
	if hosted {
		c.PublicURL, c.Secret = os.Getenv("CHESSDB_PUBLIC_URL"), os.Getenv("CHESSDB_SECRET")
		c.Allow = strings.FieldsFunc(os.Getenv("CHESSDB_ALLOW"), func(r rune) bool { return r == ',' || r == ' ' })
		if c.PublicURL == "" {
			return c, errors.New("hosted mode needs CHESSDB_PUBLIC_URL and CHESSDB_SECRET, see docs/hosting.md")
		}
	}
	return c, nil
}

func serve(data, addr string, hosted, browser bool) error {
	if !hosted && !server.IsLoopback(addr) {
		return fmt.Errorf("%s is not a localhost address: without -hosted there is no sign-in, so only this computer may connect", addr)
	}
	c, err := config(data, hosted)
	if err != nil {
		return err
	}
	// Listen first, so a second server cannot upgrade an index still in use.
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		if browser && running(addr) {
			return openBrowser("http://" + addr)
		}
		return err
	}
	defer listener.Close()
	store, err := server.Open(c)
	if err != nil {
		return err
	}
	defer store.Close()
	srv := &http.Server{
		Handler:           server.NewHandler(store),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	worker := make(chan struct{})
	go func() {
		defer close(worker)
		store.Work(ctx)
	}()
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		timeout, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		done <- srv.Shutdown(timeout)
	}()
	log.Printf("listening on http://%s", listener.Addr())
	if browser {
		if err := openBrowser("http://" + addr); err != nil {
			log.Printf("open http://%s in your browser", addr)
		}
	}
	err = srv.Serve(listener)
	stop()
	if errors.Is(err, http.ErrServerClosed) {
		err = <-done
	}
	<-worker
	return err
}

// running reports whether a Chess-DB server already has this address.
func running(addr string) bool {
	client := http.Client{Timeout: 2 * time.Second}
	res, err := client.Get("http://" + addr + "/v1/me")
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var me map[string]any
	return json.NewDecoder(res.Body).Decode(&me) == nil && me["hosted"] == false
}

func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	}
	return exec.Command("xdg-open", url).Start()
}
