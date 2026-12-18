// Package kubai embeds static Line-style SVG icons from Kubai Icons
// (https://icons.kubai.design/, MIT License, 24x24 viewBox, stroke-width 2).
package kubai

import (
	"embed"
	"sync"

	"github.com/egoist/mygo/ui"
)

//go:embed svg/*.svg
var svgFS embed.FS

var (
	cacheMu   sync.Mutex
	cache     = map[string]*ui.SVG{}
	svgToName = map[*ui.SVG]string{}
)

func load(name string) *ui.SVG {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if svg, ok := cache[name]; ok {
		return svg
	}
	data, err := svgFS.ReadFile("svg/" + name + ".svg")
	if err != nil {
		panic("kubai: missing embedded svg " + name + ": " + err.Error())
	}
	svg := ui.MustParseSVG(data)
	cache[name] = svg
	svgToName[svg] = name
	return svg
}

// NameOf returns the Kubai icon slug for an embedded *ui.SVG, if registered.
func NameOf(svg *ui.SVG) (string, bool) {
	if svg == nil {
		return "", false
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	name, ok := svgToName[svg]
	return name, ok
}

func Activity() *ui.SVG          { return load("activity") }
func ArrowDown() *ui.SVG         { return load("arrow-down") }
func ArrowLeft() *ui.SVG         { return load("arrow-left") }
func ArrowRight() *ui.SVG        { return load("arrow-right") }
func ArrowUp() *ui.SVG           { return load("arrow-up") }
func ArrowUpRight() *ui.SVG      { return load("arrow-up-right") }
func Bell() *ui.SVG              { return load("bell") }
func Box() *ui.SVG               { return load("cube") }
func Check() *ui.SVG             { return load("check") }
func ChevronDown() *ui.SVG       { return load("chevron-down") }
func ChevronRight() *ui.SVG      { return load("chevron-right") }
func ChevronUp() *ui.SVG         { return load("chevron-up") }
func CircleAlert() *ui.SVG       { return load("circle-alert") }
func CircleArrowUp() *ui.SVG     { return load("circle-arrow-up") }
func CircleCheck() *ui.SVG       { return load("circle-check") }
func Clock() *ui.SVG             { return load("clock") }
func Code() *ui.SVG              { return load("code") }
func Copy() *ui.SVG              { return load("copy") }
func Cpu() *ui.SVG               { return load("cpu") }
func Download() *ui.SVG          { return load("download") }
func ExternalLink() *ui.SVG      { return load("external-link") }
func Eye() *ui.SVG               { return load("eye") }
func FileSearch() *ui.SVG        { return load("file-search") }
func FileText() *ui.SVG          { return load("file-text") }
func Folder() *ui.SVG            { return load("folder") }
func FolderOpen() *ui.SVG        { return load("folder-open") }
func FolderPlus() *ui.SVG        { return load("folder-plus") }
func Gauge() *ui.SVG             { return load("gauge") }
func Globe() *ui.SVG             { return load("globe") }
func HardDrive() *ui.SVG         { return load("hard-drive") }
func History() *ui.SVG           { return load("history") }
func Inbox() *ui.SVG             { return load("inbox") }
func Info() *ui.SVG              { return load("info") }
func Layers() *ui.SVG            { return load("layers") }
func Link() *ui.SVG              { return load("link") }
func List() *ui.SVG              { return load("list") }
func MessageSquare() *ui.SVG     { return load("message-square") }
func Monitor() *ui.SVG           { return load("monitor") }
func Moon() *ui.SVG              { return load("moon") }
func Play() *ui.SVG              { return load("play") }
func Plus() *ui.SVG              { return load("plus") }
func RefreshCw() *ui.SVG         { return load("sync") }
func RotateCw() *ui.SVG          { return load("rotate-cw") }
func Search() *ui.SVG            { return load("search") }
func Server() *ui.SVG            { return load("server") }
func Settings() *ui.SVG          { return load("settings") }
func Share() *ui.SVG             { return load("share") }
func SlidersHorizontal() *ui.SVG { return load("sliders") }
func Square() *ui.SVG            { return load("stop") }
func Star() *ui.SVG              { return load("star") }
func Sun() *ui.SVG               { return load("sun") }
func Trash() *ui.SVG             { return load("trash") }
func TriangleAlert() *ui.SVG     { return load("triangle-alert") }
func Unlink() *ui.SVG            { return load("unlink") }
func X() *ui.SVG                 { return load("x") }
