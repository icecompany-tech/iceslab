package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage/gen"
)

func main() {
	root := flag.String("root", ".", "repository root containing packages/shared/src")
	output := flag.String("out", "assets", "empty output directory for generated assets")
	flag.Parse()
	if err := generate(*root, *output); err != nil {
		log.Fatal(err)
	}
}

func generate(root, output string) error {
	sourceDir := filepath.Join(root, "packages", "shared", "src", "subpage")
	if err := os.MkdirAll(output, 0o755); err != nil {
		return fmt.Errorf("create output: %w", err)
	}
	read := func(name string) ([]string, error) { return gen.Read(filepath.Join(sourceDir, name)) }
	css, err := read("page-css.json")
	if err != nil {
		return err
	}
	if err := writeAsset(output, "page.css", gen.JoinLF(css)); err != nil {
		return err
	}
	encoder, err := read("qrcodegen-min.json")
	if err != nil {
		return err
	}
	drawer, err := gen.ReadQRDrawer(filepath.Join(sourceDir, "qr-drawer.json"))
	if err != nil {
		return err
	}
	qr, err := gen.RenderQRScript(gen.JoinLF(encoder), drawer)
	if err != nil {
		return err
	}
	if err := writeAsset(output, "qr.js", qr); err != nil {
		return err
	}
	if err := writeAsset(output, "QR-LICENSE.txt", gen.RenderQRLicense(drawer)); err != nil {
		return err
	}
	scriptSource, err := gen.ReadPageScript(filepath.Join(sourceDir, "page-script.json"))
	if err != nil {
		return err
	}
	labelsSource, err := gen.ReadLabelSource(filepath.Join(sourceDir, "subpage-labels.json"))
	if err != nil {
		return err
	}
	labels, err := gen.ProjectLabels(labelsSource)
	if err != nil {
		return err
	}
	for _, lang := range []string{"ru", "en"} {
		localeData, ok := labels[lang]
		if !ok {
			return fmt.Errorf("labels missing %s", lang)
		}
		locale, err := gen.PageScriptLocaleFromLabels(localeData)
		if err != nil {
			return err
		}
		script, err := gen.RenderPageScript(scriptSource, locale, "__SUBPAGE_URL__")
		if err != nil {
			return err
		}
		if err := writeAsset(output, "client-"+lang+".js", script); err != nil {
			return err
		}
	}
	registry, err := gen.BuildRegistry(filepath.Join(sourceDir, "page-catalog.json"), filepath.Join(sourceDir, "glyphs.json"), filepath.Join(root, "packages", "shared", "src", "transport-catalog.json"), filepath.Join(sourceDir, "subpage-labels.json"))
	if err != nil {
		return err
	}
	if err := writeAsset(output, "registry.json", string(registry)); err != nil {
		return err
	}
	return nil
}

func writeAsset(output, name, content string) error {
	path := filepath.Join(output, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
