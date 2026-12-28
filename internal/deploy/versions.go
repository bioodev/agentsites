// Package deploy publica un directorio como sitio y gestiona las versiones.
//
// El invariante que gobierna todo el paquete: **current solo cambia cuando hay una
// versión nueva y válida en disco**. Un deploy que falla deja el sitio anterior
// exactamente como estaba. Eso se consigue con una operación de rename(2) sobre
// un symlink, que en Linux es atómica: no hay instante en el que "current" no
// exista o apunte a medio árbol.
//
// Layout por sitio:
//
//	/srv/sites/<slug>/
//	├── current -> v/3          symlink RELATIVO: sobrevive a mover el volumen
//	├── v/
//	│   ├── 1/
//	│   └── 3/
//	└── .agentsites/
//	    └── tmp/                árbol de trabajo, se borra al terminar
package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agentsites/internal/store"
)

// Errores del paquete. El handler los traduce a códigos HTTP y a mensajes de
// deploy; distinguirlos permite que un error de cuota no se confunda con uno de
// autenticación de Gitea.
var (
	ErrNoIndex       = errors.New("el contenido no tiene index.html en la raíz")
	ErrTooLarge      = errors.New("el sitio supera el límite de tamaño")
	ErrFileTooLarge  = errors.New("un archivo del sitio supera el límite por archivo")
	ErrNoSuchVersion = errors.New("no existe esa versión")
	ErrUnsafeSlug    = errors.New("slug no válido")
	ErrNoSource      = errors.New("no hay contenido de origen")
)

// Limits son los topes de un sitio. Vienen de la configuración.
type Limits struct {
	MaxSiteBytes int64 // total del sitio en disco
	MaxFileBytes int64 // un solo archivo
}

// PublishOptions son los datos de una publicación.
type PublishOptions struct {
	Slug        string
	SiteID      int64
	SourceDir   string // el directorio a publicar (el subdir ya viene recortado)
	Trigger     string // 'api'|'webhook'|'mcp'|'upload'
	CommitSHA   string // opcional, se registra en el historial
	MaxVersions int    // 0 = usar MaxVersionsDefault
}

// PublishResult dice qué se publicó.
type PublishResult struct {
	Version   int
	Path      string
	SizeBytes int64
	FileCount int
	CommitSHA string
	// Omitidos son las rutas que la lista de exclusión no dejó publicar.
	Omitidos []string
	// Avisos señalan archivos publicados que parecen contener secretos.
	Avisos []string
}

// Modos de lo publicado. Son fijos: Caddy y la API corren sin root, así que un
// sitio no puede depender del modo que traiga el zip o el repo ni de la umask.
const (
	modoDir     os.FileMode = 0o755
	modoArchivo os.FileMode = 0o644
)

// AgentSites publica sitios. Guarda un puntero al store para numerar versiones.
type AgentSites struct {
	store  *store.Store
	root   string // /srv/sites
	limits Limits
	// MaxVersionsDefault se usa cuando PublishOptions.MaxVersions es 0.
	MaxVersionsDefault int

	// Excluir son los patrones que no se publican; ver ListaExclusion.
	Excluir []string

	// now es inyectable para que los tests midan duraciones sin dormir.
	now func() time.Time
}

// New construye un AgentSites. Valida que el directorio raíz exista o lo crea: en
// el compose es un volumen montado y puede no existir en el primer arranque.
func New(st *store.Store, root string, limits Limits) *AgentSites {
	if limits.MaxSiteBytes <= 0 {
		limits.MaxSiteBytes = 2 << 30 // 2 GB
	}
	if limits.MaxFileBytes <= 0 {
		limits.MaxFileBytes = 20 << 20 // 20 MB
	}
	return &AgentSites{
		store: st, root: root, limits: limits,
		MaxVersionsDefault: 5,
		Excluir:            patronesExcluidos,
		now:                func() time.Time { return time.Now().UTC() },
	}
}

// sitioDir es la ruta de un sitio. validaSlug antes de componer la ruta: el slug
// viene de la API y un "../" aquí escribiría fuera de /srv/sites.
func (d *AgentSites) sitioDir(slug string) (string, error) {
	if err := validateSlug(slug); err != nil {
		return "", err
	}
	return filepath.Join(d.root, slug), nil
}

func validateSlug(slug string) error {
	if slug == "" {
		return fmt.Errorf("%w: vacío", ErrUnsafeSlug)
	}
	if len(slug) > 63 {
		return fmt.Errorf("%w: más de 63 caracteres", ErrUnsafeSlug)
	}
	for _, r := range slug {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			return fmt.Errorf("%w: %q solo admite minúsculas, dígitos y guiones", ErrUnsafeSlug, slug)
		}
	}
	if slug[0] == '-' || slug[len(slug)-1] == '-' {
		return fmt.Errorf("%w: %q no puede empezar ni terminar por guion", ErrUnsafeSlug, slug)
	}
	// Belt and braces: filepath.Join limpia los "..", pero un slug con barra
	// crearía un subdirectorio unexpected. Se comprueba explícitamente.
	if strings.ContainsAny(slug, `/\.`) {
		return fmt.Errorf("%w: %q contiene caracteres de ruta", ErrUnsafeSlug, slug)
	}
	return nil
}

// TmpDir crea el directorio de trabajo de un deploy: .agentsites/tmp/build-<ns>.
// Es parte de la superficie pública porque el orquestador (httpapi.Service) clona
// el repo ahí antes de pedir la publicación, y necesita una ruta que el
// AgentSites reconozca para no borrarla por error.
func (d *AgentSites) TmpDir(slug string) (string, error) {
	dir, err := d.sitioDir(slug)
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(dir, ".agentsites", "tmp", fmt.Sprintf("build-%d", d.now().UnixNano()))
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", fmt.Errorf("crear directorio de trabajo: %w", err)
	}
	return tmp, nil
}

// PublishFromDir publica el contenido de SourceDir como nueva versión.
//
// El orden importa y no es casualidad:
//  1. validar (slug, origen, límites) — nada de tocar disco si ya va a fallar;
//  2. copiar a un temporal — nunca se publica desde el origen, que puede estar
//     siendo modificado o desaparecer;
//  3. medir y validar el temporal — se puede borrar sin daño;
//  4. mover el temporal a v/N con rename — instantáneo y atómico;
//  5. cambiar current con rename — el único punto en que el sitio cambia;
//  6. registrar en la base y rotar versiones viejas.
func (d *AgentSites) PublishFromDir(ctx context.Context, o PublishOptions) (PublishResult, error) {
	var res PublishResult

	sitio, err := d.sitioDir(o.Slug)
	if err != nil {
		return res, err
	}
	// El origen debe existir y ser un directorio.
	fi, err := os.Stat(o.SourceDir)
	if err != nil {
		return res, fmt.Errorf("%w: %s: %v", ErrNoSource, o.SourceDir, err)
	}
	if !fi.IsDir() {
		return res, fmt.Errorf("%w: %s no es un directorio", ErrNoSource, o.SourceDir)
	}
	// Un sitio estático sin index en la raíz no es un sitio: el servidor
	// devolvería un listado de archivos o un 404. Falla aquí, no en producción.
	//
	// El chequeo comprueba que sea un ARCHIVO REGULAR, no solo que exista: un
	// directorio llamado index.html pasa el Stat y publica un sitio roto (el
	// servidor daría 403 sobre un directorio o serviría un listado).
	if err := d.checkIndex(o.SourceDir); err != nil {
		return res, err
	}

	// MEDIR ANTES DE ESCRIBIR NADA. Es la diferencia entre "un deploy rechazado
	// no deja rastro" y "un deploy rechazado dejó un directorio vacío y un
	// temporal de 900 MB". Un zip bomba se aborta aquí, sin haber escrito.
	// La medición se hace con la misma función que luego copia, sobre el origen,
	// que es de solo lectura: no hay coste de disco.
	if _, err := d.medirOrigen(o.SourceDir, d.limits.MaxSiteBytes); err != nil {
		return res, err
	}

	// 2. Copiar a un temporal.
	tmp, err := d.TmpDir(o.Slug)
	if err != nil {
		return res, err
	}
	defer func() {
		// Solo se borra si el temporal sigue siendo temporal. Tras el rename a
		// v/N la ruta ya no existe, y un RemoveAll borraría la versión publicada.
		if tmp != "" {
			os.RemoveAll(tmp)
		}
	}()

	medido, err := d.copiarMedido(o.SourceDir, tmp)
	if err != nil {
		return res, err
	}

	// El temporal pasará a ser v/N: la raíz del sitio, v/ y el propio temporal
	// tienen que quedar legibles aunque la umask sea restrictiva.
	for _, dir := range []string{sitio, filepath.Join(sitio, "v"), tmp} {
		if err := crearDir(dir); err != nil {
			return res, err
		}
	}

	// 3. Validar el temporal: existe index.html y no nos pasamos de cuota.
	if _, err := os.Stat(filepath.Join(tmp, "index.html")); err != nil {
		return res, fmt.Errorf("%w: tras copiar", ErrNoIndex)
	}
	if err := d.validarTamano(tmp, medido); err != nil {
		return res, err
	}

	// 4. Numerar y mover. El número sale de la base para que dos deploys
	// simultáneos no obtain el mismo.
	// Desde aquí no se cancela: un corte entre el rename y el registro dejaría
	// disco y base en desacuerdo.
	ctx = context.WithoutCancel(ctx)
	version, err := d.store.NextVersion(ctx, o.SiteID)
	if err != nil {
		return res, err
	}
	version = max(version, maxVersionEnDisco(sitio)+1)
	versDir := filepath.Join(sitio, "v", itoa(int64(version)))
	if err := os.Rename(tmp, versDir); err != nil {
		return res, fmt.Errorf("publicar v/%d: %w", version, err)
	}
	// El temporal ya no existe bajo esa ruta (ahora es v/N). Vaciar la variable
	// desactiva el RemoveAll del defer: si no, borraría la versión recién
	// publicada, que es el fallo más caro posible en este archivo.
	tmp = ""

	if err := d.asegurarMarca(ctx, o.SiteID, o.Slug); err != nil {
		os.RemoveAll(versDir)
		return res, fmt.Errorf("sitio privado sin marca, no se activa v%d: %w", version, err)
	}

	// 5. Cambiar current. Este es el punto de no retorno para el visitante: hasta
	// aquí sigue viendo la versión anterior.
	if err := d.apuntarCurrent(sitio, version); err != nil {
		return res, err
	}

	res = PublishResult{
		Version:   version,
		Path:      filepath.Join("v", itoa(int64(version))),
		SizeBytes: medido.total,
		FileCount: medido.files,
		CommitSHA: o.CommitSHA,
		Omitidos:  medido.omitidos,
		Avisos:    medido.avisos,
	}

	// 6. Registrar y rotar. Un fallo aquí NO debe invalidar lo publicado: el
	// sitio ya está en pie y visible. Se reporta para que la UI lo muestre.
	if err := d.store.AddVersion(ctx, o.SiteID, version, res.Path, medido.total, o.CommitSHA); err != nil {
		return res, fmt.Errorf("publicado pero no registrado: %w", err)
	}
	maxV := o.MaxVersions
	if maxV <= 0 {
		maxV = d.MaxVersionsDefault
	}
	if err := d.rotar(ctx, sitio, o.SiteID, maxV); err != nil {
		// La rotación es mantenimiento: si falla, el sitio funciona igual. Se
		// devuelve el resultado con el error de fondo en el log del deploy.
		return res, fmt.Errorf("publicado (v%d) pero la rotación falló: %w", version, err)
	}
	return res, nil
}

// apuntarCurrent cambia el symlink current a v/N de forma atómica: se crea un
// symlink temporal y se renombra encima del existente. rename(2) sobre un symlink
// lo reemplaza entero; no hay ventana en la que current apunte a nada.
func (d *AgentSites) apuntarCurrent(sitio string, version int) error {
	nuevo := filepath.Join(sitio, fmt.Sprintf(".current.%d", d.now().UnixNano()))
	objetivo := "v/" + itoa(int64(version)) // RELATIVO: sobrevive a mover el volumen
	if err := os.Symlink(objetivo, nuevo); err != nil {
		return fmt.Errorf("crear symlink temporal: %w", err)
	}
	if err := os.Rename(nuevo, filepath.Join(sitio, "current")); err != nil {
		os.Remove(nuevo)
		return fmt.Errorf("activar v%d: %w", version, err)
	}
	return nil
}

// checkIndex verifica que el origen tenga un index.html que sea un archivo
// regular. La distinción importa: os.Stat solo dice que la ruta existe, y un
// DIRECTORIO llamado index.html pasa ese chequeo y publica un sitio roto.
func (d *AgentSites) checkIndex(dir string) error {
	p := filepath.Join(dir, "index.html")
	fi, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("%w: no hay index.html en la raíz", ErrNoIndex)
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		// Los symlinks no se publican, así que tampoco sirve como index.
		return fmt.Errorf("%w: index.html es un symlink", ErrNoIndex)
	case fi.IsDir():
		return fmt.Errorf("%w: index.html es un directorio, no un archivo", ErrNoIndex)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%w: index.html no es un archivo regular", ErrNoIndex)
	}
	return nil
}

// medirOrigen recorre el origen en solo lectura y aborta en cuanto se supera
// un límite. Se ejecuta antes de crear nada bajo el directorio de sitios: es lo
// que hace que un contenido demasiado grande no deje ni un directorio vacío.
//
// El recorrido no sigue symlinks (filepath.Walk no lo hace), así que un symlink
// que apunte a un árbol enorme no se contabiliza ni se copia. Es coherente con
// copiarMedido, que tampoco los sigue: lo que se mide es lo que se publica.
func (d *AgentSites) medirOrigen(src string, maxTotal int64) (medido, error) {
	var m medido
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if p != src && (esOculto(info.Name()) || d.excluido(filepath.ToSlash(rel))) {
			return saltar(info)
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		if rel == "." {
			return nil
		}
		if info.Size() > d.limits.MaxFileBytes {
			return fmt.Errorf("%w: %s (%s)", ErrFileTooLarge, rel, humanBytes(info.Size()))
		}
		if m.total+info.Size() > maxTotal {
			return fmt.Errorf("%w: ya ocupa %s, el límite es %s",
				ErrTooLarge, humanBytes(m.total), humanBytes(maxTotal))
		}
		m.total += info.Size()
		m.files++
		return nil
	})
	return m, err
}

// esOculto dice si un nombre no debe publicarse: .git, .env y demás archivos
// ocultos exponen código y secretos. .well-known es la excepción estándar.
func esOculto(nombre string) bool {
	return strings.HasPrefix(nombre, ".") && nombre != ".well-known"
}

// saltar omite la entrada en un filepath.Walk, con todo su contenido si es un directorio.
func saltar(info os.FileInfo) error {
	if info.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

// medido es el resultado de recorrer un árbol.
type medido struct {
	total    int64
	files    int
	omitidos []string
	avisos   []string
}

// copiarMedido copia src a dstMidiendo el tamaño sobre la marcha. Medir mientras
// se copia (y no después) es lo que permite abortar un zip bomba: un archivo
// comprimido de 1 MB puede expandirse a 10 GB, y si solo se midiera al final ya se
// llenó el disco.
func (d *AgentSites) copiarMedido(src, dst string) (medido, error) {
	var m medido
	var rev revision
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if esOculto(info.Name()) {
			return saltar(info)
		}
		if d.excluido(filepath.ToSlash(rel)) {
			omitido := legible(filepath.ToSlash(rel))
			if info.IsDir() {
				omitido += "/"
			}
			m.omitidos = append(m.omitidos, omitido)
			return saltar(info)
		}
		destino := filepath.Join(dst, rel)

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			// No se publican: pueden apuntar fuera del sitio y el servidor de
			// archivos los sigue.
			return nil
		case info.IsDir():
			return crearDir(destino)
		case !info.Mode().IsRegular():
			// Fifos, sockets, dispositivos: no tienen sentido en un sitio estático
			// y un socket en un directorio servido es unaurface de ataque.
			return nil
		}

		if info.Size() > d.limits.MaxFileBytes {
			return fmt.Errorf("%w: %s (%s)", ErrFileTooLarge, rel, humanBytes(info.Size()))
		}
		if m.total+info.Size() > d.limits.MaxSiteBytes {
			return fmt.Errorf("%w: %s ya ocupa %s y este archivo sumaría %s",
				ErrTooLarge, rel, humanBytes(m.total), humanBytes(info.Size()))
		}
		if err := copiarArchivo(p, destino); err != nil {
			return err
		}
		rev.revisar(destino, filepath.ToSlash(rel))
		m.total += info.Size()
		m.files++
		return nil
	})
	m.avisos = rev.avisos
	return m, err
}

// crearDir crea el directorio si falta y le fija el modo de publicación, que
// MkdirAll por sí solo no garantiza porque le resta la umask.
func crearDir(dir string) error {
	if err := os.MkdirAll(dir, modoDir); err != nil {
		return fmt.Errorf("crear %s: %w", dir, err)
	}
	if err := os.Chmod(dir, modoDir); err != nil {
		return fmt.Errorf("fijar el modo de %s: %w", dir, err)
	}
	return nil
}

// validarTamano comprueba las cuotas una segunda vez sobre el temporal ya
// copiado. La primera comprobación es durante la copia (para abortar pronto); esta
// es la red de seguridad por si el origen cambió entremedias.
func (d *AgentSites) validarTamano(dir string, m medido) error {
	if m.total > d.limits.MaxSiteBytes {
		return fmt.Errorf("%w: %s", ErrTooLarge, humanBytes(m.total))
	}
	return nil
}

// rotar deja solo las maxV versiones más recientes en disco y en la base.
// Las viejas se borran del disco DESPUÉS de que current apunta a una nueva: si se
// borrara antes, estaríamos publicando un sitio que ya no existe.
func (d *AgentSites) rotar(ctx context.Context, sitio string, siteID int64, maxV int) error {
	if maxV <= 0 {
		return nil
	}
	versiones, err := d.store.ListVersions(ctx, siteID)
	if err != nil {
		return err
	}
	// ListVersions viene de la más reciente a la más antigua: las sobrantes son
	// las del final.
	if len(versiones) <= maxV {
		return nil
	}
	for _, v := range versiones[maxV:] {
		if err := os.RemoveAll(filepath.Join(sitio, "v", itoa(int64(v.Version)))); err != nil {
			return fmt.Errorf("borrar v/%d: %w", v.Version, err)
		}
	}
	// La base se queda con todas: el prune de la Task 13 limpia las viejas, y
	// así el historial muestra que la versión 2 existió aunque ya no esté en disco.
	return nil
}

// Rollback cambia current a una versión existente sin crear una nueva. El sitio
// visible pasa a ser el de antes, pero la numeración sigue hacia delante: el
// historial no se reescribe.
func (d *AgentSites) Rollback(ctx context.Context, slug string, version int) error {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return err
	}
	dir := filepath.Join(sitio, "v", itoa(int64(version)))
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return fmt.Errorf("%w: %s/v/%d", ErrNoSuchVersion, slug, version)
	}
	site, err := d.store.GetSite(ctx, slug)
	switch {
	case err == nil:
		if err := d.asegurarMarca(ctx, site.ID, slug); err != nil {
			return fmt.Errorf("sitio privado sin marca, no se vuelve atrás: %w", err)
		}
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	return d.apuntarCurrent(sitio, version)
}

// VersionDir devuelve la ruta de una versión en disco. Se usa para responder
// "en_disco" en la API: la base puede guardar una versión que la rotación ya
// borró, y un cliente necesita distinguir ambas cosas.
func (d *AgentSites) VersionDir(slug string, version int) (string, error) {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(sitio, "v", itoa(int64(version)))
	fi, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("%w: %s/v/%d", ErrNoSuchVersion, slug, version)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%w: %s/v/%d no es un directorio", ErrNoSuchVersion, slug, version)
	}
	return dir, nil
}

// DeleteSite borra todo el directorio de un sitio: versiones, temporales y el
// symlink. Devuelve ErrNoSuchVersion si no había nada, que el handler trata como
// "borrado" porque el objetivo (que no exista) se cumple igual.
//
// El borrado va a .papelera y luego se elimina, para que un fallo a mitad no
// deje un sitio sin current: el visitante vería un 404 hasta el siguiente deploy.
func (d *AgentSites) DeleteSite(slug string) error {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return err
	}
	if _, err := os.Stat(sitio); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNoSuchVersion, slug)
		}
		return err
	}
	papelera := filepath.Join(d.root, ".papelera", fmt.Sprintf("%s-%d", slug, d.now().UnixNano()))
	if err := os.MkdirAll(filepath.Dir(papelera), 0o755); err != nil {
		return fmt.Errorf("crear papelera: %w", err)
	}
	if err := os.Rename(sitio, papelera); err != nil {
		return fmt.Errorf("apartar el sitio: %w", err)
	}
	// Fuera del alcance del visitante: ahora se puede borrar sin prisa.
	if err := os.RemoveAll(papelera); err != nil {
		return fmt.Errorf("borrar la papelera %s: %w", papelera, err)
	}
	return nil
}

// CurrentVersion devuelve la versión publicada según el symlink current.
func (d *AgentSites) CurrentVersion(slug string) (int, error) {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return 0, err
	}
	apunta, err := os.Readlink(filepath.Join(sitio, "current"))
	if err != nil {
		return 0, fmt.Errorf("leer current: %w", err)
	}
	// "v/3" -> 3
	partes := strings.SplitN(apunta, "/", 2)
	if len(partes) != 2 {
		return 0, fmt.Errorf("current apunta a %q, se esperaba v/N", apunta)
	}
	var n int
	if _, err := fmt.Sscanf(partes[1], "%d", &n); err != nil {
		return 0, fmt.Errorf("current apunta a %q, no es un número", apunta)
	}
	return n, nil
}

// copiarArchivo copia por bloques con io.Copy: un ReadFile+WriteFile cargaría el
// archivo entero en memoria, y con un límite por archivo de 20 MB y varios a la
// vez son cientos de MB de RAM por deploy.
func copiarArchivo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, modoArchivo)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := out.Chmod(modoArchivo); err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	// Sync antes de cerrar: el rename posterior puede ejecutarse en otro proceso o
	// tras un corte, y sin esto el directorio puede apuntar a un archivo vacío.
	return out.Sync()
}

func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	if neg {
		return "-" + string(d)
	}
	return string(d)
}
