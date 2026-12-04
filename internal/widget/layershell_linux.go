//go:build linux && !nowidget

package widget

// #cgo pkg-config: gtk+-3.0 gtk-layer-shell-0
// #include <stdlib.h>
// #include <gtk/gtk.h>
// #include <gtk-layer-shell.h>
import "C"

import (
	"unsafe"

	"github.com/gotk3/gotk3/gdk"
	"github.com/gotk3/gotk3/gtk"
)

type edge int

const (
	edgeLeft   edge = C.GTK_LAYER_SHELL_EDGE_LEFT
	edgeRight  edge = C.GTK_LAYER_SHELL_EDGE_RIGHT
	edgeTop    edge = C.GTK_LAYER_SHELL_EDGE_TOP
	edgeBottom edge = C.GTK_LAYER_SHELL_EDGE_BOTTOM
)

func nativeWindow(w *gtk.Window) *C.GtkWindow {
	return (*C.GtkWindow)(unsafe.Pointer(w.Native()))
}

func layerShellSupported() bool {
	return C.gtk_layer_is_supported() != 0
}

func layerInit(w *gtk.Window) {
	win := nativeWindow(w)
	C.gtk_layer_init_for_window(win)
	C.gtk_layer_set_layer(win, C.GTK_LAYER_SHELL_LAYER_BOTTOM)
	C.gtk_layer_set_keyboard_mode(win, C.GTK_LAYER_SHELL_KEYBOARD_MODE_NONE)
	C.gtk_layer_set_exclusive_zone(win, 0)
	ns := C.CString("awac")
	C.gtk_layer_set_namespace(win, ns)
	C.free(unsafe.Pointer(ns))
}

func layerAnchor(w *gtk.Window, e edge, margin int) {
	win := nativeWindow(w)
	C.gtk_layer_set_anchor(win, C.GtkLayerShellEdge(e), C.gboolean(1))
	C.gtk_layer_set_margin(win, C.GtkLayerShellEdge(e), C.int(margin))
}

func layerMonitor(w *gtk.Window, m *gdk.Monitor) {
	C.gtk_layer_set_monitor(nativeWindow(w), (*C.GdkMonitor)(unsafe.Pointer(m.Native())))
}

func layerReset(w *gtk.Window) {
	win := nativeWindow(w)
	for _, e := range []edge{edgeLeft, edgeRight, edgeTop, edgeBottom} {
		C.gtk_layer_set_anchor(win, C.GtkLayerShellEdge(e), C.gboolean(0))
		C.gtk_layer_set_margin(win, C.GtkLayerShellEdge(e), 0)
	}
	C.gtk_layer_set_monitor(win, nil)
}
