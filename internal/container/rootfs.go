package container

// rootfs.go — Sistema de archivos raíz del contenedor
//
// Para que el contenedor crea que tiene su propio sistema de archivos,
// usamos una técnica llamada pivot_root (o chroot en casos simples).
//
// CHROOT vs PIVOT_ROOT:
//
//   chroot(2): cambia el directorio "/" del proceso actual.
//     Simple pero tiene una debilidad: si el proceso tiene acceso a un
//     file descriptor del directorio raíz real, puede escapar del chroot.
//
//   pivot_root(2): intercambia el "/" del mount namespace actual con un
//     directorio nuevo. Es más seguro porque:
//     a) Opera a nivel de mount namespace (no solo del proceso)
//     b) El mount namespace es de nuestra exclusividad (CLONE_NEWNS)
//     c) El viejo "/" queda en un subdirectorio que podemos desmontar
//
// OVERLAY FILESYSTEM (no implementado aquí, pero importante saberlo):
//
//   Docker y containerd usan overlay filesystem para crear "capas".
//   Una imagen es un conjunto de capas de solo lectura apiladas.
//   Cuando un contenedor escribe un archivo, va a una capa superior de
//   lectura/escritura (la "upper layer"). Así múltiples contenedores
//   comparten las capas base sin duplicar datos.
//
//   Para este proyecto usamos una carpeta de rootfs directamente (más simple).

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// SetupRootFS configura el sistema de archivos del contenedor usando pivot_root.
//
// Pasos:
//  1. Bind mount del rootfs sobre sí mismo → lo convierte en mount point
//  2. Crear directorio .old-root dentro del rootfs
//  3. pivot_root: "/" pasa a ser rootfs, el viejo "/" queda en /.old-root
//  4. Chdir a "/"
//  5. Desmontar /.old-root (ya no lo necesitamos)
//  6. Eliminar /.old-root
func SetupRootFS(rootfs string) error {
	// Verificar que el rootfs existe
	if _, err := os.Stat(rootfs); err != nil {
		return fmt.Errorf("rootfs no encontrado en %s: %w", rootfs, err)
	}

	// Paso 1: Bind mount del rootfs sobre sí mismo.
	// pivot_root requiere que el nuevo root sea un mount point.
	// Un bind mount hace que el kernel trate el directorio como un punto de montaje.
	if err := syscall.Mount(rootfs, rootfs, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return fmt.Errorf("bind mount de rootfs: %w", err)
	}

	// Paso 2: Crear directorio para el viejo root dentro del rootfs.
	// Este directorio es temporal y será desmontado en el paso 5.
	oldRoot := filepath.Join(rootfs, ".old-root")
	if err := os.MkdirAll(oldRoot, 0700); err != nil {
		return fmt.Errorf("crear directorio .old-root: %w", err)
	}

	// Paso 3: pivot_root(newroot, putold)
	// - newroot: el nuevo directorio raíz (nuestro rootfs)
	// - putold: donde montar el viejo root (para poder desmontarlo después)
	//
	// Después de esta llamada, "/" apunta al rootfs del contenedor.
	if err := unix.PivotRoot(rootfs, oldRoot); err != nil {
		return fmt.Errorf("pivot_root(%s, %s): %w", rootfs, oldRoot, err)
	}

	// Paso 4: Cambiar el directorio de trabajo al nuevo "/".
	// Necesario porque pivot_root no cambia el cwd automáticamente.
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("chdir a /: %w", err)
	}

	// Paso 5: Desmontar el viejo root.
	// MNT_DETACH: lo desvincula inmediatamente aunque haya procesos usándolo.
	// Ahora el contenedor no puede ver nada del sistema de archivos del host.
	if err := unix.Unmount("/.old-root", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("desmontar viejo root: %w", err)
	}

	// Paso 6: Eliminar el directorio temporal.
	if err := os.Remove("/.old-root"); err != nil {
		// No es fatal: el directorio podría estar en uso o ya eliminado
		fmt.Fprintf(os.Stderr, "advertencia: no se pudo eliminar /.old-root: %v\n", err)
	}

	return nil
}

// PrepareOverlayRootFS configura un rootfs usando Overlay Filesystem.
// Esto permite que múltiples contenedores compartan la misma imagen base
// sin duplicar datos en disco.
//
// El overlay filesystem tiene 3 capas:
//   - lowerdir: la imagen base (solo lectura)
//   - upperdir: cambios del contenedor (lectura/escritura)
//   - workdir:  directorio de trabajo interno del kernel
//   - merged:   el resultado final que ve el contenedor
func PrepareOverlayRootFS(imageDir, containerID string) (string, error) {
	base := filepath.Join("/var/lib/orquestador/containers", containerID)

	dirs := map[string]string{
		"upper":  filepath.Join(base, "upper"),  // cambios del contenedor
		"work":   filepath.Join(base, "work"),   // directorio de trabajo del kernel
		"merged": filepath.Join(base, "merged"), // vista combinada (el rootfs real)
	}

	for name, path := range dirs {
		if err := os.MkdirAll(path, 0755); err != nil {
			return "", fmt.Errorf("crear directorio %s: %w", name, err)
		}
	}

	// Opciones del overlay filesystem:
	// lowerdir = imagen base (solo lectura, puede ser un stack de capas separadas por ':')
	// upperdir = directorio donde se guardan los cambios del contenedor
	// workdir  = directorio auxiliar que el kernel necesita (debe estar en el mismo fs que upperdir)
	opts := fmt.Sprintf(
		"lowerdir=%s,upperdir=%s,workdir=%s",
		imageDir, dirs["upper"], dirs["work"],
	)

	mergedDir := dirs["merged"]
	if err := syscall.Mount("overlay", mergedDir, "overlay", 0, opts); err != nil {
		return "", fmt.Errorf("montar overlay fs: %w\n(¿el kernel tiene soporte para overlay? Verifica con: modprobe overlay)", err)
	}

	return mergedDir, nil
}

// CleanupOverlayRootFS desmonta y limpia el overlay filesystem de un contenedor.
func CleanupOverlayRootFS(containerID string) error {
	mergedDir := filepath.Join("/var/lib/orquestador/containers", containerID, "merged")

	if err := unix.Unmount(mergedDir, unix.MNT_DETACH); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("desmontar overlay: %w", err)
	}

	containerDir := filepath.Join("/var/lib/orquestador/containers", containerID)
	return os.RemoveAll(containerDir)
}
