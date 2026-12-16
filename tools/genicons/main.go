//go:build ignore

// tools/genicons generates EasyDAV's crisp flat geometric logo across all formats:
//   - internal/ui/assets/logo.svg        (crisp vector logo & favicon)
//   - internal/ui/assets/favicon.ico     (multi-size 16/32/48/256 ICO)
//   - internal/ui/assets/icon-256.png    (256x256 PNG for Linux desktop / .desktop)
//   - assets/icons/easydav.ico           (Windows ICO)
//   - assets/icons/easydav.icns          (macOS ICNS)
//   - assets/icons/easydav-256.png       (256x256 PNG)
//   - rsrc_windows_amd64.syso            (Windows x64 PE resource object linked into .exe)
//   - rsrc_windows_arm64.syso            (Windows ARM64 PE resource object linked into .exe)
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

const logoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 256 256" width="256" height="256">
  <!-- Solid flat graphite tile (no gradients, no glow) -->
  <rect x="8" y="8" width="240" height="240" rx="44" fill="#1C2430"/>
  <rect x="12" y="12" width="232" height="232" rx="40" fill="none" stroke="#303D4F" stroke-width="4"/>

  <!-- Classic geometric folder silhouette -->
  <path d="M48 76 C48 67 55 60 64 60 L108 60 C114 60 119 63 122 68 L130 80 L192 80 C201 80 208 87 208 96 L208 182 C208 191 201 198 192 198 L64 198 C55 198 48 191 48 182 Z" fill="#F4F6F8"/>

  <!-- Subtle folder crease -->
  <rect x="48" y="96" width="160" height="6" fill="#DCE2E8"/>

  <!-- Bold signal-orange bidirectional transfer mark -->
  <!-- Right arrow -->
  <path d="M84 122 L146 122 L146 110 L174 130 L146 150 L146 138 L84 138 Z" fill="#E85D22"/>
  <!-- Left arrow -->
  <path d="M172 164 L110 164 L110 152 L82 172 L110 192 L110 180 L172 180 Z" fill="#1C2430"/>
</svg>
`

// Supersampled pure-Go rasterizer for the exact same flat geometric logo design.
func renderLogo(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	bgTile := color.NRGBA{0x1C, 0x24, 0x30, 0xFF}
	borderCol := color.NRGBA{0x30, 0x3D, 0x4F, 0xFF}
	folderCol := color.NRGBA{0xF4, 0xF6, 0xF8, 0xFF}
	creaseCol := color.NRGBA{0xDC, 0xE2, 0xE8, 0xFF}
	orangeCol := color.NRGBA{0xE8, 0x5D, 0x22, 0xFF}
	darkArrow := color.NRGBA{0x1C, 0x24, 0x30, 0xFF}

	// 4x4 supersampling for crisp anti-aliased edges at every size (16..256).
	const ss = 4
	scale := 256.0 / float64(size)

	sampleAt := func(x, y float64) color.NRGBA {
		// Outer rounded rect [8..248] r=44
		if !inRoundedRect(x, y, 8, 8, 240, 240, 44) {
			return color.NRGBA{0, 0, 0, 0}
		}
		col := bgTile
		// Inner border ring
		if inRoundedRect(x, y, 10, 10, 236, 236, 42) && !inRoundedRect(x, y, 14, 14, 228, 228, 38) {
			col = borderCol
		}

		// Folder body: seamless tab + angled shoulder + main body [48..208, 80..198]
		inFolder := false
		if inRoundedRect(x, y, 48, 80, 160, 118, 16) {
			inFolder = true
		} else if inRoundedRect(x, y, 48, 60, 68, 42, 14) {
			inFolder = true
		} else if x >= 48 && x <= 116 && y >= 74 && y <= 104 {
			// Seamless straight left edge & tab base
			inFolder = true
		} else if x >= 100 && x <= 116 && y >= 60 && y <= 84 {
			// Crisp straight top-right tab shoulder before diagonal
			inFolder = true
		} else if x >= 115 && x <= 134 && y >= 60 && y <= 88 {
			// Angled folder tab slope from (116,60) to (132,80)
			if y >= 60+(x-116)*(20.0/16.0) {
				inFolder = true
			}
		}

		if inFolder {
			col = folderCol
			if y >= 96 && y < 102 {
				col = creaseCol
			}
			// Right arrow (signal orange): shaft (84..146, 122..138), head (146,110)-(174,130)-(146,150)
			inRightArrow := (x >= 84 && x <= 146 && y >= 122 && y <= 138) ||
				inTriangle(x, y, 146, 110, 174, 130, 146, 150)
			if inRightArrow {
				col = orangeCol
			}
			// Left arrow (dark slate): shaft (110..172, 164..180), head (110,152)-(82,172)-(110,192)
			inLeftArrow := (x >= 110 && x <= 172 && y >= 164 && y <= 180) ||
				inTriangle(x, y, 110, 152, 82, 172, 110, 192)
			if inLeftArrow {
				col = darkArrow
			}
		}
		return col
	}

	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var rSum, gSum, bSum, aSum float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					cx := (float64(px) + (float64(sx)+0.5)/ss) * scale
					cy := (float64(py) + (float64(sy)+0.5)/ss) * scale
					c := sampleAt(cx, cy)
					a := float64(c.A) / 255.0
					rSum += float64(c.R) * a
					gSum += float64(c.G) * a
					bSum += float64(c.B) * a
					aSum += a
				}
			}
			total := float64(ss * ss)
			alpha := aSum / total
			if alpha <= 0 {
				img.SetNRGBA(px, py, color.NRGBA{0, 0, 0, 0})
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(math.Round(rSum / aSum)),
				G: uint8(math.Round(gSum / aSum)),
				B: uint8(math.Round(bSum / aSum)),
				A: uint8(math.Round(alpha * 255.0)),
			})
		}
	}
	return img
}

func inRoundedRect(x, y, rx, ry, w, h, r float64) bool {
	if x < rx || x > rx+w || y < ry || y > ry+h {
		return false
	}
	// Check 4 corners
	cx := x
	cy := y
	if x < rx+r {
		cx = rx + r
	} else if x > rx+w-r {
		cx = rx + w - r
	}
	if y < ry+r {
		cy = ry + r
	} else if y > ry+h-r {
		cy = ry + h - r
	}
	dx := x - cx
	dy := y - cy
	return dx*dx+dy*dy <= r*r
}

func inTriangle(px, py, x1, y1, x2, y2, x3, y3 float64) bool {
	sign := func(ax, ay, bx, by, cx, cy float64) float64 {
		return (ax-cx)*(by-cy) - (bx-cx)*(ay-cy)
	}
	d1 := sign(px, py, x1, y1, x2, y2)
	d2 := sign(px, py, x2, y2, x3, y3)
	d3 := sign(px, py, x3, y3, x1, y1)
	hasNeg := (d1 < 0) || (d2 < 0) || (d3 < 0)
	hasPos := (d1 > 0) || (d2 > 0) || (d3 > 0)
	return !(hasNeg && hasPos)
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type iconSlice struct {
	size int
	png  []byte
}

// buildICO creates a standard Windows .ico file containing PNG-encoded frames (supported since Windows Vista).
func buildICO(frames []iconSlice) []byte {
	var buf bytes.Buffer
	// ICONDIR: Reserved(0), Type(1=icon), Count
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(frames)))

	offset := uint32(6 + 16*len(frames))
	for _, fr := range frames {
		dim := uint8(fr.size)
		if fr.size >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)                                           // Width
		buf.WriteByte(dim)                                           // Height
		buf.WriteByte(0)                                             // ColorCount
		buf.WriteByte(0)                                             // Reserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))       // Planes
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))      // BitCount
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(fr.png)))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(fr.png))
	}
	for _, fr := range frames {
		buf.Write(fr.png)
	}
	return buf.Bytes()
}

// buildICNS creates a standard macOS .icns container with 128x128 (ic07) and 256x256 (ic08) PNG icons.
func buildICNS(png128, png256 []byte) []byte {
	var body bytes.Buffer
	writeChunk := func(ostype string, data []byte) {
		body.WriteString(ostype)
		_ = binary.Write(&body, binary.BigEndian, uint32(8+len(data)))
		body.Write(data)
	}
	writeChunk("ic07", png128)
	writeChunk("ic08", png256)

	var out bytes.Buffer
	out.WriteString("icns")
	_ = binary.Write(&out, binary.BigEndian, uint32(8+body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

// buildWindowsSYSO generates a minimal valid COFF object file (.syso) containing a PE .rsrc section
// with RT_ICON (3) entries and an RT_GROUP_ICON (14) directory so Go embeds the icon directly into .exe.
// machine: 0x8664 (AMD64) or 0xAA64 (ARM64).
func buildWindowsSYSO(machine uint16, frames []iconSlice) []byte {
	// Build RT_GROUP_ICON payload (GRPICONDIR + GRPICONDIRENTRY[N])
	var grp bytes.Buffer
	_ = binary.Write(&grp, binary.LittleEndian, uint16(0))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(len(frames)))
	for i, fr := range frames {
		dim := uint8(fr.size)
		if fr.size >= 256 {
			dim = 0
		}
		grp.WriteByte(dim)
		grp.WriteByte(dim)
		grp.WriteByte(0)
		grp.WriteByte(0)
		_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
		_ = binary.Write(&grp, binary.LittleEndian, uint16(32))
		_ = binary.Write(&grp, binary.LittleEndian, uint32(len(fr.png)))
		_ = binary.Write(&grp, binary.LittleEndian, uint16(i+1)) // nID matches RT_ICON ID
	}
	grpData := grp.Bytes()

	// Layout of .rsrc section:
	// Level 1 (Root): 2 types -> RT_ICON (3), RT_GROUP_ICON (14)
	// Level 2:
	//   - RT_ICON dir: len(frames) entries (IDs 1..N)
	//   - RT_GROUP_ICON dir: 1 entry (ID 1)
	// Level 3 (Language 0x0409 en-US):
	//   - len(frames) dirs for RT_ICON + 1 dir for RT_GROUP_ICON
	// DataEntry structs (16 bytes each): len(frames) + 1
	// Raw payloads (4-byte aligned)

	const (
		dirHeaderSize = 16
		dirEntrySize  = 8
		dataEntrySize = 16
		dirFlag       = uint32(0x80000000)
		rtIcon        = uint32(3)
		rtGroupIcon   = uint32(14)
		langEnUS      = uint32(0x0409)
	)
	// Relocation type for 32-bit RVA (ADDR32NB) differs by architecture:
	//   AMD64 (0x8664): IMAGE_REL_AMD64_ADDR32NB = 0x0003
	//   ARM64 (0xAA64): IMAGE_REL_ARM64_ADDR32NB = 0x0002
	relocAddr32NB := uint16(0x0003)
	if machine == 0xAA64 {
		relocAddr32NB = 0x0002
	}

	n := len(frames)

	rootOff := uint32(0)
	rootSize := uint32(dirHeaderSize + 2*dirEntrySize)

	iconNameDirOff := rootOff + rootSize
	iconNameDirSize := uint32(dirHeaderSize + n*dirEntrySize)

	grpNameDirOff := iconNameDirOff + iconNameDirSize
	grpNameDirSize := uint32(dirHeaderSize + 1*dirEntrySize)

	langDirsOff := grpNameDirOff + grpNameDirSize
	langDirUnit := uint32(dirHeaderSize + 1*dirEntrySize)
	langDirsTotal := uint32(n+1) * langDirUnit

	dataEntriesOff := langDirsOff + langDirsTotal
	dataEntriesTotal := uint32(n+1) * dataEntrySize

	payloadsOff := align4(dataEntriesOff + dataEntriesTotal)

	// Calculate payload offsets
	payloadOffsets := make([]uint32, n+1)
	cur := payloadsOff
	for i := 0; i < n; i++ {
		payloadOffsets[i] = cur
		cur = align4(cur + uint32(len(frames[i].png)))
	}
	payloadOffsets[n] = cur
	cur = align4(cur + uint32(len(grpData)))
	rsrcSize := cur

	rsrc := make([]byte, rsrcSize)
	putDir := func(off uint32, idEntries [][2]uint32) {
		// Characteristics(4), TimeDateStamp(4), Major(2), Minor(2), NumNamed(2), NumID(2)
		binary.LittleEndian.PutUint16(rsrc[off+14:], uint16(len(idEntries)))
		eOff := off + dirHeaderSize
		for _, e := range idEntries {
			binary.LittleEndian.PutUint32(rsrc[eOff:], e[0])
			binary.LittleEndian.PutUint32(rsrc[eOff+4:], e[1])
			eOff += dirEntrySize
		}
	}

	// Level 1: Root (sorted by ID ascending: 3, 14)
	putDir(rootOff, [][2]uint32{
		{rtIcon, iconNameDirOff | dirFlag},
		{rtGroupIcon, grpNameDirOff | dirFlag},
	})

	// Level 2: RT_ICON IDs 1..n
	iconNameEntries := make([][2]uint32, n)
	for i := 0; i < n; i++ {
		iconNameEntries[i] = [2]uint32{uint32(i + 1), (langDirsOff + uint32(i)*langDirUnit) | dirFlag}
	}
	putDir(iconNameDirOff, iconNameEntries)

	// Level 2: RT_GROUP_ICON ID 1
	putDir(grpNameDirOff, [][2]uint32{
		{1, (langDirsOff + uint32(n)*langDirUnit) | dirFlag},
	})

	// Level 3 & DataEntries + Relocations (one ADDR32NB relocation per DataEntry.OffsetToData)
	type reloc struct {
		virtualAddr uint32
		symIdx      uint32
		typ         uint16
	}
	var relocs []reloc

	for i := 0; i <= n; i++ {
		lOff := langDirsOff + uint32(i)*langDirUnit
		dOff := dataEntriesOff + uint32(i)*dataEntrySize
		putDir(lOff, [][2]uint32{{langEnUS, dOff}})

		var size uint32
		if i < n {
			size = uint32(len(frames[i].png))
			copy(rsrc[payloadOffsets[i]:], frames[i].png)
		} else {
			size = uint32(len(grpData))
			copy(rsrc[payloadOffsets[n]:], grpData)
		}
		// OffsetToData holds section-relative offset; ADDR32NB relocation converts it to image RVA.
		binary.LittleEndian.PutUint32(rsrc[dOff:], payloadOffsets[i])
		binary.LittleEndian.PutUint32(rsrc[dOff+4:], size)
		relocs = append(relocs, reloc{
			virtualAddr: dOff,
			symIdx:      0, // Symbol 0 = ".rsrc" section symbol
			typ:         relocAddr32NB,
		})
	}

	// Assemble COFF object:
	// [20B FileHeader] + [40B SectionHeader ".rsrc"] + [rsrc data] + [relocs (10B each)] + [1 Symbol (18B)] + [4B StringTable]
	const (
		fileHeaderSize = 20
		secHeaderSize  = 40
		relocSize      = 10
		symSize        = 18
	)

	rsrcFileOff := uint32(fileHeaderSize + secHeaderSize)
	relocFileOff := rsrcFileOff + uint32(len(rsrc))
	symTableOff := relocFileOff + uint32(len(relocs)*relocSize)

	var coff bytes.Buffer
	// COFF File Header (20 bytes)
	_ = binary.Write(&coff, binary.LittleEndian, machine)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1))          // NumberOfSections
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))          // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, symTableOff)        // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1))          // NumberOfSymbols
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))          // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))          // Characteristics

	// Section Header ".rsrc" (40 bytes)
	var secName [8]byte
	copy(secName[:], ".rsrc")
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))               // VirtualSize (0 in obj)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))               // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rsrc)))       // SizeOfRawData
	_ = binary.Write(&coff, binary.LittleEndian, rsrcFileOff)             // PointerToRawData
	_ = binary.Write(&coff, binary.LittleEndian, relocFileOff)            // PointerToRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))               // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(len(relocs)))     // NumberOfRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))               // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0x40000040))      // CNT_INITIALIZED_DATA | MEM_READ

	// Section Data
	coff.Write(rsrc)

	// Relocations
	for _, rl := range relocs {
		_ = binary.Write(&coff, binary.LittleEndian, rl.virtualAddr)
		_ = binary.Write(&coff, binary.LittleEndian, rl.symIdx)
		_ = binary.Write(&coff, binary.LittleEndian, rl.typ)
	}

	// Symbol 0: ".rsrc" section static symbol (18 bytes)
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // Type
	coff.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	coff.WriteByte(0)                                       // NumberOfAuxSymbols

	// Empty String Table (4 bytes length = 4)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}

func align4(n uint32) uint32 {
	return (n + 3) &^ 3
}

func writeOut(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("wrote %s (%d bytes)\n", path, len(data))
}

func main() {
	sizes := []int{16, 32, 48, 128, 256}
	pngs := make(map[int][]byte, len(sizes))
	for _, sz := range sizes {
		b, err := encodePNG(renderLogo(sz))
		if err != nil {
			panic(err)
		}
		pngs[sz] = b
	}

	icoFrames := []iconSlice{
		{size: 16, png: pngs[16]},
		{size: 32, png: pngs[32]},
		{size: 48, png: pngs[48]},
		{size: 256, png: pngs[256]},
	}
	icoData := buildICO(icoFrames)
	icnsData := buildICNS(pngs[128], pngs[256])

	// UI assets
	writeOut("internal/ui/assets/logo.svg", []byte(logoSVG))
	writeOut("internal/ui/assets/favicon.ico", icoData)
	writeOut("internal/ui/assets/icon-256.png", pngs[256])

	// Standalone desktop icons
	writeOut("assets/icons/easydav.svg", []byte(logoSVG))
	writeOut("assets/icons/easydav.ico", icoData)
	writeOut("assets/icons/easydav.icns", icnsData)
	writeOut("assets/icons/easydav-256.png", pngs[256])

	// Windows PE resource objects automatically linked by `go build` for GOOS=windows!
	writeOut("rsrc_windows_amd64.syso", buildWindowsSYSO(0x8664, icoFrames))
	writeOut("rsrc_windows_arm64.syso", buildWindowsSYSO(0xAA64, icoFrames))
}
