package main

import (
	"encoding/xml"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	msixNSFoundation = "http://schemas.microsoft.com/appx/manifest/foundation/windows10"
	msixNSUAP        = "http://schemas.microsoft.com/appx/manifest/uap/windows10"
	msixNSUAP3       = "http://schemas.microsoft.com/appx/manifest/uap/windows10/3"
	msixNSDesktop    = "http://schemas.microsoft.com/appx/manifest/desktop/windows10"
	msixNSRescap     = "http://schemas.microsoft.com/appx/manifest/foundation/windows10/restrictedcapabilities"
)

type msixPackageManifest struct {
	XMLName             xml.Name         `xml:"Package"`
	IgnorableNamespaces string           `xml:"IgnorableNamespaces,attr"`
	Attrs               []xml.Attr       `xml:",any,attr"`
	Identity            msixIdentity     `xml:"Identity"`
	Properties          msixProperties   `xml:"Properties"`
	Dependencies        msixDependencies `xml:"Dependencies"`
	Resources           msixResources    `xml:"Resources"`
	Applications        msixApplications `xml:"Applications"`
	Capabilities        msixCapabilities `xml:"Capabilities"`
}

type msixIdentity struct {
	Name                  string `xml:"Name,attr"`
	Publisher             string `xml:"Publisher,attr"`
	Version               string `xml:"Version,attr"`
	ProcessorArchitecture string `xml:"ProcessorArchitecture,attr"`
}

type msixProperties struct {
	DisplayName          string `xml:"DisplayName"`
	PublisherDisplayName string `xml:"PublisherDisplayName"`
	Logo                 string `xml:"Logo"`
}

type msixDependencies struct {
	TargetDeviceFamily []msixTargetDeviceFamily `xml:"TargetDeviceFamily"`
}

type msixTargetDeviceFamily struct {
	Name             string `xml:"Name,attr"`
	MinVersion       string `xml:"MinVersion,attr"`
	MaxVersionTested string `xml:"MaxVersionTested,attr"`
}

type msixResources struct {
	Resource []msixResource `xml:"Resource"`
}

type msixResource struct {
	Language string `xml:"Language,attr"`
}

type msixApplications struct {
	Application []msixApplication `xml:"Application"`
}

type msixApplication struct {
	ID             string             `xml:"Id,attr"`
	Executable     string             `xml:"Executable,attr"`
	EntryPoint     string             `xml:"EntryPoint,attr"`
	VisualElements msixVisualElements `xml:"http://schemas.microsoft.com/appx/manifest/uap/windows10 VisualElements"`
	Extensions     msixExtensions     `xml:"Extensions"`
}

type msixVisualElements struct {
	DisplayName       string          `xml:"DisplayName,attr"`
	Description       string          `xml:"Description,attr"`
	BackgroundColor   string          `xml:"BackgroundColor,attr"`
	Square150x150Logo string          `xml:"Square150x150Logo,attr"`
	Square44x44Logo   string          `xml:"Square44x44Logo,attr"`
	DefaultTile       msixDefaultTile `xml:"http://schemas.microsoft.com/appx/manifest/uap/windows10 DefaultTile"`
}

type msixDefaultTile struct {
	Wide310x150Logo   string              `xml:"Wide310x150Logo,attr"`
	Square71x71Logo   string              `xml:"Square71x71Logo,attr"`
	Square310x310Logo string              `xml:"Square310x310Logo,attr"`
	ShowNameOnTiles   msixShowNameOnTiles `xml:"http://schemas.microsoft.com/appx/manifest/uap/windows10 ShowNameOnTiles"`
}

type msixShowNameOnTiles struct {
	ShowOn []msixShowOn `xml:"http://schemas.microsoft.com/appx/manifest/uap/windows10 ShowOn"`
}

type msixShowOn struct {
	Tile string `xml:"Tile,attr"`
}

type msixExtensions struct {
	Extension []msixExtension `xml:"http://schemas.microsoft.com/appx/manifest/uap/windows10/3 Extension"`
}

type msixExtension struct {
	Category          string                `xml:"Category,attr"`
	Executable        string                `xml:"Executable,attr"`
	EntryPoint        string                `xml:"EntryPoint,attr"`
	AppExecutionAlias msixAppExecutionAlias `xml:"http://schemas.microsoft.com/appx/manifest/uap/windows10/3 AppExecutionAlias"`
}

type msixAppExecutionAlias struct {
	ExecutionAlias msixExecutionAlias `xml:"http://schemas.microsoft.com/appx/manifest/desktop/windows10 ExecutionAlias"`
}

type msixExecutionAlias struct {
	Alias string `xml:"Alias,attr"`
}

type msixCapabilities struct {
	Capability []msixCapability `xml:"http://schemas.microsoft.com/appx/manifest/foundation/windows10/restrictedcapabilities Capability"`
}

type msixCapability struct {
	Name string `xml:"Name,attr"`
}

func TestMSIXManifestAndAssets(t *testing.T) {
	msixDir := filepath.Join("..", "..", "build", "windows", "msix")
	manifestPath := filepath.Join(msixDir, "AppxManifest.xml")

	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read AppxManifest.xml: %v", err)
	}

	var pkg msixPackageManifest
	if err := xml.Unmarshal(raw, &pkg); err != nil {
		t.Fatalf("unmarshal AppxManifest.xml: %v", err)
	}

	if pkg.XMLName.Space != msixNSFoundation {
		t.Fatalf("Package namespace = %q, want %q", pkg.XMLName.Space, msixNSFoundation)
	}
	if pkg.IgnorableNamespaces != "uap uap3 desktop rescap" {
		t.Fatalf("IgnorableNamespaces = %q, want %q", pkg.IgnorableNamespaces, "uap uap3 desktop rescap")
	}

	wantXMLNS := map[string]string{
		"uap":     msixNSUAP,
		"uap3":    msixNSUAP3,
		"desktop": msixNSDesktop,
		"rescap":  msixNSRescap,
	}
	gotXMLNS := make(map[string]string)
	for _, attr := range pkg.Attrs {
		if attr.Name.Space == "xmlns" {
			gotXMLNS[attr.Name.Local] = attr.Value
		}
	}
	for prefix, want := range wantXMLNS {
		if gotXMLNS[prefix] != want {
			t.Fatalf("xmlns:%s = %q, want %q", prefix, gotXMLNS[prefix], want)
		}
	}

	if pkg.Identity.Name != "crueber.MetisPKB" {
		t.Fatalf("Identity.Name = %q, want %q", pkg.Identity.Name, "crueber.MetisPKB")
	}
	if pkg.Identity.Publisher != "CN=74B17B2F-97BB-41DD-86CE-4308E40D608C" {
		t.Fatalf("Identity.Publisher = %q, want Partner Center publisher", pkg.Identity.Publisher)
	}
	if pkg.Identity.Version != "__MSIX_VERSION__" {
		t.Fatalf("Identity.Version = %q, want placeholder __MSIX_VERSION__", pkg.Identity.Version)
	}
	if pkg.Identity.ProcessorArchitecture != "__MSIX_ARCH__" {
		t.Fatalf("Identity.ProcessorArchitecture = %q, want placeholder __MSIX_ARCH__", pkg.Identity.ProcessorArchitecture)
	}

	if pkg.Properties.DisplayName != "Metis PKB" {
		t.Fatalf("Properties.DisplayName = %q, want %q", pkg.Properties.DisplayName, "Metis PKB")
	}
	if pkg.Properties.PublisherDisplayName != "crueber" {
		t.Fatalf("Properties.PublisherDisplayName = %q, want %q", pkg.Properties.PublisherDisplayName, "crueber")
	}
	if pkg.Properties.Logo != `Assets\StoreLogo.png` {
		t.Fatalf("Properties.Logo = %q, want %q", pkg.Properties.Logo, `Assets\StoreLogo.png`)
	}

	if len(pkg.Dependencies.TargetDeviceFamily) != 1 {
		t.Fatalf("TargetDeviceFamily count = %d, want 1", len(pkg.Dependencies.TargetDeviceFamily))
	}
	tdf := pkg.Dependencies.TargetDeviceFamily[0]
	if tdf.Name != "Windows.Desktop" || tdf.MinVersion != "10.0.19041.0" || tdf.MaxVersionTested != "10.0.26100.0" {
		t.Fatalf("unexpected TargetDeviceFamily: %+v", tdf)
	}

	if len(pkg.Resources.Resource) != 1 || pkg.Resources.Resource[0].Language != "en-us" {
		t.Fatalf("unexpected Resources: %+v", pkg.Resources.Resource)
	}

	if len(pkg.Applications.Application) != 1 {
		t.Fatalf("Application count = %d, want 1", len(pkg.Applications.Application))
	}
	app := pkg.Applications.Application[0]
	if app.ID != "MetisDesktop" || app.Executable != "metis-desktop.exe" || app.EntryPoint != "Windows.FullTrustApplication" {
		t.Fatalf("unexpected Application: %+v", app)
	}
	ve := app.VisualElements
	if ve.DisplayName != "Metis PKB" || ve.BackgroundColor != "transparent" || ve.Description == "" {
		t.Fatalf("unexpected VisualElements metadata: %+v", ve)
	}
	if ve.Square150x150Logo != `Assets\Square150x150Logo.png` || ve.Square44x44Logo != `Assets\Square44x44Logo.png` {
		t.Fatalf("unexpected VisualElements logos: %+v", ve)
	}
	if ve.DefaultTile.Wide310x150Logo != `Assets\Wide310x150Logo.png` ||
		ve.DefaultTile.Square71x71Logo != `Assets\SmallTile.png` ||
		ve.DefaultTile.Square310x310Logo != `Assets\LargeTile.png` {
		t.Fatalf("unexpected DefaultTile logos: %+v", ve.DefaultTile)
	}
	if len(ve.DefaultTile.ShowNameOnTiles.ShowOn) != 2 ||
		ve.DefaultTile.ShowNameOnTiles.ShowOn[0].Tile != "square150x150Logo" ||
		ve.DefaultTile.ShowNameOnTiles.ShowOn[1].Tile != "wide310x150Logo" {
		t.Fatalf("unexpected ShowNameOnTiles: %+v", ve.DefaultTile.ShowNameOnTiles.ShowOn)
	}

	if len(app.Extensions.Extension) != 1 {
		t.Fatalf("Extension count = %d, want 1", len(app.Extensions.Extension))
	}
	ext := app.Extensions.Extension[0]
	if ext.Category != "windows.appExecutionAlias" ||
		ext.Executable != "metis.exe" ||
		ext.EntryPoint != "Windows.FullTrustApplication" ||
		ext.AppExecutionAlias.ExecutionAlias.Alias != "metis.exe" {
		t.Fatalf("unexpected AppExecutionAlias extension: %+v", ext)
	}

	if len(pkg.Capabilities.Capability) != 1 || pkg.Capabilities.Capability[0].Name != "runFullTrust" {
		t.Fatalf("unexpected Capabilities: %+v", pkg.Capabilities.Capability)
	}

	referencedLogos := []string{
		pkg.Properties.Logo,
		ve.Square44x44Logo,
		ve.Square150x150Logo,
		ve.DefaultTile.Square71x71Logo,
		ve.DefaultTile.Square310x310Logo,
		ve.DefaultTile.Wide310x150Logo,
	}

	type assetSpec struct {
		file          string
		width, height int
		wide          bool
	}
	expectedByStem := map[string][]assetSpec{
		"StoreLogo": {
			{file: "StoreLogo.scale-100.png", width: 50, height: 50},
			{file: "StoreLogo.scale-200.png", width: 100, height: 100},
		},
		"Square44x44Logo": {
			{file: "Square44x44Logo.scale-100.png", width: 44, height: 44},
			{file: "Square44x44Logo.scale-200.png", width: 88, height: 88},
			{file: "Square44x44Logo.targetsize-24_altform-unplated.png", width: 24, height: 24},
			{file: "Square44x44Logo.targetsize-48_altform-unplated.png", width: 48, height: 48},
			{file: "Square44x44Logo.targetsize-256_altform-unplated.png", width: 256, height: 256},
		},
		"Square150x150Logo": {
			{file: "Square150x150Logo.scale-100.png", width: 150, height: 150},
			{file: "Square150x150Logo.scale-200.png", width: 300, height: 300},
		},
		"SmallTile": {
			{file: "SmallTile.scale-100.png", width: 71, height: 71},
			{file: "SmallTile.scale-200.png", width: 142, height: 142},
		},
		"LargeTile": {
			{file: "LargeTile.scale-100.png", width: 310, height: 310},
			{file: "LargeTile.scale-200.png", width: 620, height: 620},
		},
		"Wide310x150Logo": {
			{file: "Wide310x150Logo.scale-100.png", width: 310, height: 150, wide: true},
			{file: "Wide310x150Logo.scale-200.png", width: 620, height: 300, wide: true},
		},
	}

	assetsDir := filepath.Join(msixDir, "Assets")
	checked := make(map[string]bool)
	for _, ref := range referencedLogos {
		if !strings.HasPrefix(ref, `Assets\`) || !strings.HasSuffix(ref, ".png") {
			t.Fatalf("unexpected logo reference format: %q", ref)
		}
		stem := strings.TrimSuffix(strings.TrimPrefix(ref, `Assets\`), ".png")
		specs, ok := expectedByStem[stem]
		if !ok {
			t.Fatalf("unhandled logo stem %q from %q", stem, ref)
		}
		for _, spec := range specs {
			checked[spec.file] = true
			fullPath := filepath.Join(assetsDir, spec.file)
			f, err := os.Open(fullPath)
			if err != nil {
				t.Fatalf("open asset %s: %v", spec.file, err)
			}
			img, err := png.Decode(f)
			_ = f.Close()
			if err != nil {
				t.Fatalf("decode PNG asset %s: %v", spec.file, err)
			}
			b := img.Bounds()
			if b.Dx() != spec.width || b.Dy() != spec.height {
				t.Fatalf("asset %s dimensions = %dx%d, want %dx%d", spec.file, b.Dx(), b.Dy(), spec.width, spec.height)
			}
			if spec.wide {
				for _, pt := range [][2]int{{0, 0}, {b.Dx() - 1, 0}, {0, b.Dy() - 1}, {b.Dx() - 1, b.Dy() - 1}} {
					_, _, _, a := img.At(pt[0], pt[1]).RGBA()
					if a != 0 {
						t.Fatalf("wide asset %s pixel (%d,%d) alpha = %d, want 0 (transparent padding)", spec.file, pt[0], pt[1], a)
					}
				}
			}
		}
	}

	if len(checked) != 15 {
		t.Fatalf("verified %d assets, want 15", len(checked))
	}
}
