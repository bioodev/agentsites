// Comando agentsites: servidor de la API de despliegue de sitios estáticos.
//
//	(agentsites)  arranca el servidor HTTP
//	--check     comprueba su propio /healthz y sale 0/1 (healthcheck en scratch)
//	version     imprime la versión
//
// El binario no lleva shell ni libc: la imagen final es `scratch`. Por eso
// `--check` existe y no puede ser un `curl` contra localhost.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"agentsites/internal/config"
	"agentsites/internal/httpapi"
)

// version se sobrescribe en el build: -ldflags "-X main.version=..."
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, errVersionRequested) {
			return
		}
		// slog escribe a stderr con timestamp; en scratch no hay nada más.
		slog.Error("arranque fallido", "err", err)
		os.Exit(1)
	}
}

var errVersionRequested = errors.New("version solicitada")

func run(args []string) error {
	fs := flag.NewFlagSet("agentsites", flag.ContinueOnError)
	check := fs.Bool("check", false, "comprueba el propio /healthz y sale 0/1")
	showVersion := fs.Bool("version", false, "imprime la versión y sale")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *showVersion {
		fmt.Printf("agentsites %s\n", version)
		return errVersionRequested
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("configuración: %w", err)
	}

	// El logger nunca debe ver el token: se registra la config con los secretos
	// reemplazados, no el struct entero.
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if *check {
		return healthCheck(cfg.Addr)
	}

	if err := os.MkdirAll(cfg.SitesDir, 0o755); err != nil {
		return fmt.Errorf("crear %s: %w", cfg.SitesDir, err)
	}

	srv, err := httpapi.New(cfg, log)
	if err != nil {
		return fmt.Errorf("arrancar api: %w", err)
	}
	// Aplica AGENTSITES_RETENTION: al arrancar y después una vez al día.
	srv.IniciarPurga(24 * time.Hour)

	httpSrv := &http.Server{
		Addr:    cfg.Addr,
		Handler: srv.Handler(),
		// Cotas de servidor: sin ellas, un cliente lento mantiene conexiones abiertas
		// indefinidamente y el proceso se queda sin descriptores.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute, // subidas de zip grandes
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Info("escuchando",
			"addr", cfg.Addr, "sites_dir", cfg.SitesDir, "db", cfg.DBPath,
			"base_url", cfg.BaseURL, "version", version)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		srv.Close()
		return err
	case <-ctx.Done():
		log.Info("señal recibida, cerrando")
		// Shutdown primero: espera a que terminen las peticiones en vuelo. Solo
		// después se cierra la base, porque cerrarla antes dejaría consultas a
		// medio hacer contra una base cerrada.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := httpSrv.Shutdown(shutdownCtx)
		if cerr := srv.Close(); cerr != nil {
			log.Error("cerrar base", "err", cerr)
		}
		return err
	}
}

// healthCheck hace un GET a su propio /healthz. Es lo único que puede hacer el
// healthcheck en una imagen `scratch`: no hay curl, ni wget, ni sh.
func healthCheck(addr string) error {
	if addr == "" {
		addr = ":8080"
	}
	// Si escucha en todas las interfaces, se consulta por loopback.
	host := addr
	if h, p, err := net.SplitHostPort(addr); err == nil {
		if h == "" || h == "0.0.0.0" || h == "::" {
			host = net.JoinHostPort("127.0.0.1", p)
		}
	}
	c := &http.Client{Timeout: 4 * time.Second}
	resp, err := c.Get("http://" + host + "/healthz")
	if err != nil {
		return fmt.Errorf("healthz inaccesible: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz devolvió %d", resp.StatusCode)
	}
	return nil
}
