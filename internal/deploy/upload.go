package deploy

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// Errores de la subida de zip. Se distinguen para que el handler dé el código
// HTTP correcto: una ruta insegura es un 400 del cliente, una cuota superada es
// un 413, y un fichero que no es zip también es un 400.
var (
	ErrUnsafeZip      = errors.New("el zip contiene una entrada insegura")
	ErrNotZip         = errors.New("el archivo no es un zip válido")
	ErrUploadTooLarge = errors.New("la subida supera el límite")
)

// PublishZipOptions describe un deploy por subida de zip.
type PublishZipOptions struct {
	Slug        string
	SiteID      int64
	Source      io.Reader // el cuerpo del zip
	MaxUpload   int64     // tope del COMPRIMIDO que se acepta; 0 = sin tope
	MaxVersions int
}

// PublishZip extrae un zip a un árbol temporal y lo publica reutilizando
// PublishFromDir. La publicación de verdad —validar el index, medir, copiar,
// rename a v/N y swap del symlink current— vive en un único sitio; duplicarla
// aquí sería la forma más fácil de que un camino publicara sin ser atómico.
//
// Lo que la subida añade, y que el flujo de Gitea no tiene, es que el contenido
// viene comprimido y de una fuente no confiable:
//
//   - cada entrada se valida antes de escribirla: sin "..", sin rutas absolutas,
//     sin barras invertidas, sin symlinks y sin bytes nulos (zip-slip);
//   - la cuota se mide MIENTRAS se extrae, no después: un zip de 1 MB puede
//     expandirse a gigabytes y, si se midiera al final, el disco ya estaría lleno.
func (d *AgentSites) PublishZip(ctx context.Context, o PublishZipOptions) (PublishResult, error) {
	var res PublishResult
	if o.Source == nil {
		return res, fmt.Errorf("%w: sin contenido que subir", ErrNoSource)
	}
	if err := validateSlug(o.Slug); err != nil {
		return res, err
	}

	// Directorio de trabajo bajo la raíz de sitios (mismo volumen, para que la
	// copia posterior no cruce sistemas de archivos) pero FUERA del directorio
	// del sitio: un rechazo no debe dejar creado /srv/sites/<slug>. El prefijo
	// "." lo mantiene oculto al file server, como .papelera.
	if err := os.MkdirAll(d.root, 0o755); err != nil {
		return res, fmt.Errorf("crear la raíz de sitios: %w", err)
	}
	raiz, err := os.MkdirTemp(d.root, ".upload-")
	if err != nil {
		return res, fmt.Errorf("crear el temporal de la subida: %w", err)
	}
	// El defer solo borra si `raiz` sigue siendo el temporal. Aquí nunca se
	// renombra `raiz` —lo que se publica es su subdirectorio y lo copia
	// PublishFromDir—, pero vaciar la variable al salir evita el fallo clásico
	// si algún día este código pasa a renombrar: borrar lo recién publicado.
	defer func() {
		if raiz != "" {
			os.RemoveAll(raiz)
		}
	}()

	// El zip se vuelca a un archivo porque archive/zip necesita ReaderAt y un
	// tamaño conocido; cargarlo en memoria serían cientos de MB de RAM por subida.
	zipsrc := filepath.Join(raiz, "subida.zip")
	if err := d.spoolZip(o.Source, zipsrc, o.MaxUpload); err != nil {
		return res, err
	}
	// La extracción va a un subdirectorio para que el .zip spoolado no se cuele
	// como si fuera contenido del sitio.
	contenido := filepath.Join(raiz, "contenido")
	if err := os.MkdirAll(contenido, 0o755); err != nil {
		return res, fmt.Errorf("crear el directorio de extracción: %w", err)
	}
	if err := d.extraerZip(zipsrc, contenido); err != nil {
		return res, err
	}

	// Desde aquí es exactamente el flujo de Gitea, con el trigger "upload".
	return d.PublishFromDir(ctx, PublishOptions{
		Slug: o.Slug, SiteID: o.SiteID, SourceDir: contenido,
		Trigger: "upload", MaxVersions: o.MaxVersions,
	})
}

// spoolZip copia el cuerpo a un archivo, abortando si supera maxUpload.
// El tamaño se controla al leer y no al final: confiar en Content-Length deja la
// puerta abierta a un cliente que miente, y medir al terminar significa que el
// disco ya se llenó.
func (d *AgentSites) spoolZip(src io.Reader, dst string, maxUpload int64) error {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("crear el temporal del zip: %w", err)
	}
	defer f.Close()

	if maxUpload > 0 {
		// Se lee un byte de más para poder distinguir "cabe justo" de "se pasa".
		n, err := io.Copy(f, io.LimitReader(src, maxUpload+1))
		if err != nil {
			return fmt.Errorf("leer la subida: %w", err)
		}
		if n > maxUpload {
			return fmt.Errorf("%w: el zip supera %s", ErrUploadTooLarge, humanBytes(maxUpload))
		}
		return nil
	}
	if _, err := io.Copy(f, src); err != nil {
		return fmt.Errorf("leer la subida: %w", err)
	}
	return nil
}

// maxEntradasZip acota los archivos y carpetas de una subida.
const maxEntradasZip = 10_000

// maxProfundidadZip acota las carpetas que una sola entrada puede crear.
const maxProfundidadZip = 32

// errorDeEntrada distingue un zip incoherente (400) de un fallo del servidor, y
// nunca devuelve la ruta interna.
func errorDeEntrada(nombre string, err error) error {
	if len(nombre) > 80 {
		nombre = nombre[:80] + "…"
	}
	for _, e := range []error{syscall.ENOTDIR, syscall.EISDIR, syscall.EEXIST, syscall.ENAMETOOLONG} {
		if errors.Is(err, e) {
			return fmt.Errorf("%w: %q no se puede crear: nombre inválido o repetido", ErrUnsafeZip, nombre)
		}
	}
	var deRuta *fs.PathError
	if errors.As(err, &deRuta) {
		err = deRuta.Err
	}
	return fmt.Errorf("crear %q: %w", nombre, err)
}

// extraerZip recorre las entradas del zip y las escribe bajo dest, validando
// cada nombre antes de tocar el disco y midiendo el tamaño ya extraído.
func (d *AgentSites) extraerZip(zipPath, dest string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotZip, err)
	}
	defer zr.Close()

	// Las entradas vacías no cuentan en bytes, pero sí ocupan el disco.
	if len(zr.File) > maxEntradasZip {
		return fmt.Errorf("%w: tiene %d entradas, el máximo es %d", ErrUnsafeZip, len(zr.File), maxEntradasZip)
	}

	var medido int64
	for _, f := range zr.File {
		rel, err := rutaSegura(f.Name)
		if err != nil {
			return fmt.Errorf("%w: %q: %v", ErrUnsafeZip, f.Name, err)
		}
		if rel == "." {
			continue
		}
		if strings.Count(rel, "/") >= maxProfundidadZip {
			return fmt.Errorf("%w: hay carpetas anidadas a más de %d niveles", ErrUnsafeZip, maxProfundidadZip)
		}
		// Un symlink dentro del zip se rechaza, no se copia: crear un symlink
		// desde contenido no confiable permite que una entrada posterior escriba
		// fuera del árbol (el enlace apunta a /etc y luego se abre para escribir).
		// Un sitio estático no los necesita.
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q es un symlink", ErrUnsafeZip, f.Name)
		}
		destino := filepath.Join(dest, rel)

		// Los directorios pueden venir con el bit de modo o solo con el nombre
		// acabado en "/"; ambos cuentan.
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			if err := os.MkdirAll(destino, 0o755); err != nil {
				return errorDeEntrada(f.Name, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(destino), 0o755); err != nil {
			return errorDeEntrada(f.Name, err)
		}
		n, err := d.extraerArchivo(f, destino, medido)
		if err != nil {
			return err
		}
		medido += n
	}
	return nil
}

// rutaSegura valida el nombre de una entrada del zip y devuelve su ruta relativa
// limpia. Es la defensa contra el zip-slip: un nombre como "../../etc/passwd" o
// "/etc/passwd" escribiría fuera del destino si se usara tal cual.
func rutaSegura(nombre string) (string, error) {
	if nombre == "" {
		return "", errors.New("nombre vacío")
	}
	if strings.ContainsRune(nombre, 0) {
		return "", errors.New("byte nulo en el nombre")
	}
	// El zip usa "/" como separador. Una barra invertida es legal en un nombre
	// unix, pero también es como un zip creado en Windows escribe separadores:
	// se rechaza en vez de convertirla, porque convertir cambiaría el nombre de
	// un archivo legítimo.
	if strings.ContainsRune(nombre, '\\') {
		return "", fmt.Errorf("el nombre %q contiene barra invertida", nombre)
	}
	limpio := path.Clean(nombre)
	if path.IsAbs(limpio) {
		return "", fmt.Errorf("ruta absoluta %q", nombre)
	}
	if limpio == ".." || strings.HasPrefix(limpio, "../") {
		return "", fmt.Errorf("la ruta %q escapa del destino", nombre)
	}
	return limpio, nil
}

// extraerArchivo escribe una entrada, con tope en el menor entre el límite por
// archivo y lo que le queda al sitio. Devuelve los bytes escritos.
//
// Se copia un byte de más que el tope para poder distinguir "cabe justo" de "se
// pasa por uno": si se copiaran solo `tope` bytes, un archivo que se pasa
// quedaría truncado y parecería válido.
func (d *AgentSites) extraerArchivo(f *zip.File, destino string, medido int64) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: abrir %s: %v", ErrNotZip, f.Name, err)
	}
	defer rc.Close()

	// El modo del zip se ignora: con uno sin lectura para el dueño, un proceso sin
	// root no podría copiar el archivo al publicarlo.
	out, err := os.OpenFile(destino, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, modoArchivo)
	if err != nil {
		return 0, errorDeEntrada(f.Name, err)
	}
	defer out.Close()

	limite := d.limits.MaxFileBytes
	if restante := d.limits.MaxSiteBytes - medido; restante < limite {
		limite = restante
	}
	if limite < 0 {
		limite = 0
	}
	n, err := io.CopyN(out, rc, limite+1)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, fmt.Errorf("%w: descomprimir %s: %v", ErrNotZip, f.Name, err)
	}
	if n > limite {
		if medido+n > d.limits.MaxSiteBytes {
			return n, fmt.Errorf("%w: %s hace que el sitio supere %s",
				ErrTooLarge, f.Name, humanBytes(d.limits.MaxSiteBytes))
		}
		return n, fmt.Errorf("%w: %s supera %s", ErrFileTooLarge, f.Name, humanBytes(d.limits.MaxFileBytes))
	}
	if err := out.Sync(); err != nil {
		return n, fmt.Errorf("sincronizar %s: %w", destino, err)
	}
	return n, nil
}
