package httpapi

import (
	"context"
	"time"
)

// IniciarPurga aplica AGENTSITES_RETENTION: purga al arrancar y luego en cada tick
// de `cada`. Un fallo se registra y no detiene la purga. Close la cancela y espera
// a que termine antes de cerrar la base.
func (s *Server) IniciarPurga(cada time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.purgaCancel = cancel
	s.purgaDone = done
	go func() {
		defer close(done)
		s.purgar(ctx)
		t := time.NewTicker(cada)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.purgar(ctx)
			}
		}
	}()
}

// purgar borra lo que supera la retención y deja constancia si borró algo.
func (s *Server) purgar(ctx context.Context) {
	res, err := s.store.Prune(ctx, s.cfg.Retention)
	if err != nil {
		// Al cerrar, la cancelación hace fallar la consulta: no es un error real.
		if ctx.Err() == nil {
			s.log.Error("purgar historial", "err", err)
		}
		return
	}
	if res.Deployments > 0 || res.Events > 0 {
		s.log.Info("historial purgado", "deployments", res.Deployments, "eventos", res.Events)
	}
}
