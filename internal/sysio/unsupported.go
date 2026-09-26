//go:build !(linux || darwin || freebsd || netbsd || openbsd || windows)

package sysio

// achilles supports Linux (primary), macOS, the BSDs and Windows. Building for any
// other target stops here with a readable error instead of a cascade of
// undefined syscall symbols.
var _ = achilles_supports_only_linux_macos_bsd_and_windows
