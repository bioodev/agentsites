package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"agentsites/internal/gitea"
)

// errClonGrande corta un clon que no cabe en la cuota de un sitio.
var errClonGrande = errors.New("el repo supera el tamaño permitido")

// clonarAcotado clona vigilando el tamaño en disco: git no tiene un tope propio.
// Cuenta también .git, así que el límite es holgado respecto de lo publicado.
func (s *Service) clonarAcotado(ctx context.Context, o gitea.CloneOptions) (gitea.Commit, error) {
	ctx, cancelar := context.WithCancelCause(ctx)
	defer cancelar(nil)

	excedido := func() error {
		if s.maxClon > 0 && tamanoEnDisco(o.DestDir) > s.maxClon {
			return fmt.Errorf("%w (%d MB)", errClonGrande, s.maxClon>>20)
		}
		return nil
	}
	go func() {
		reloj := time.NewTicker(time.Second)
		defer reloj.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-reloj.C:
				if err := excedido(); err != nil {
					cancelar(err)
					return
				}
			}
		}
	}()

	commit, err := s.gitea.Clone(ctx, o)
	if causa := context.Cause(ctx); errors.Is(causa, errClonGrande) {
		return commit, causa
	}
	if err != nil {
		return commit, err
	}
	// Un clon rápido puede terminar antes de la primera medición.
	return commit, excedido()
}

// tamanoEnDisco suma los archivos bajo dir; lo que no se pueda leer no cuenta.
func tamanoEnDisco(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
