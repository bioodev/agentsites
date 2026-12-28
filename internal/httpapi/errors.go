package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
)

var errConfigNil = errors.New("httpapi.New: config nil")

// responseRecorder marca si ya se escribió la cabecera, para poder enviar un 500
// solo cuando el handler no ha respondido todavía.
type responseRecorder struct {
	http.ResponseWriter
	wroteHeader bool
	status      int
}

func (rr *responseRecorder) WriteHeader(status int) {
	if !rr.wroteHeader {
		rr.wroteHeader = true
		rr.status = status
	}
	rr.ResponseWriter.WriteHeader(status)
}

func (rr *responseRecorder) Write(b []byte) (int, error) {
	if !rr.wroteHeader {
		rr.wroteHeader = true
		rr.status = http.StatusOK
	}
	return rr.ResponseWriter.Write(b)
}

// Flush propaga el vaciado: sin esto, un recorder rompe el streaming de SSE,
// que el registro de deploys usará para seguir el progreso en vivo.
func (rr *responseRecorder) Flush() {
	if f, ok := rr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// withRecover evita que un panic en un handler tumbe el proceso entero. Un servicio
// que despliega sitios puede quedarse sin memoria a mitad de una subida; que eso
// 有关系 el proceso es peor que devolver 500 en esa request.
//
// El recorder se instala AQUÍ, alrededor de next, no dentro del defer: si se
// creara solo en la recuperación, `w` seguiría siendo el ResponseWriter original y
// nunca sabríamos si el handler ya había respondido.
func withRecover(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rr := &responseRecorder{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				log.Error("panic en handler",
					"method", r.Method, "path", r.URL.Path,
					"panic", fmt.Sprint(rec),
					"stack", string(debug.Stack()),
				)
				if !rr.wroteHeader {
					writeError(rr, http.StatusInternalServerError, "internal_error", "error interno")
				}
			}
		}()
		next.ServeHTTP(rr, r)
	})
}
