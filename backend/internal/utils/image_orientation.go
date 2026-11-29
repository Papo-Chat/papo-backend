package utils

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
)

// Orientações EXIF (tag 0x0112): como os pixels gravados precisam ser
// transformados para a imagem ficar na posição correta.
//
//	1 nenhuma            2 espelho horizontal   3 rotação de 180°
//	4 espelho vertical   5 transposta           6 rotação de 90° horária
//	7 transversa         8 rotação de 270° horária
const (
	orientationNormal   = 1
	orientationMaxValue = 8

	exifTagOrientation = 0x0112
	exifTypeShort      = 3
	exifIFDEntrySize   = 12
)

var exifSegmentPrefix = []byte("Exif\x00\x00")

// imageOrientation lê a orientação EXIF (1 a 8) de um JPEG (segmento APP1
// "Exif") ou de um WebP (chunk "EXIF"). Qualquer outro formato, ausência da
// tag, valor fora de 1..8 ou dado truncado/malformado resulta em 1 (sem
// transformação). O conteúdo é hostil: toda leitura é limitada pelo tamanho
// real do buffer, nenhum offset ou contagem lido do arquivo é confiado e
// nada é alocado a partir deles.
func imageOrientation(content []byte) int {
	switch {
	case len(content) >= 2 && content[0] == 0xFF && content[1] == 0xD8:
		return jpegOrientation(content)
	case len(content) >= 12 && string(content[0:4]) == "RIFF" && string(content[8:12]) == "WEBP":
		return webpOrientation(content)
	default:
		return orientationNormal
	}
}

// jpegOrientation percorre os segmentos do JPEG até o primeiro APP1 "Exif"
// (que vem antes dos dados da imagem) e lê a orientação dele.
func jpegOrientation(content []byte) int {
	pos := 2 // depois do SOI
	for pos+4 <= len(content) {
		if content[pos] != 0xFF {
			return orientationNormal
		}
		marker := content[pos+1]
		switch {
		case marker == 0xFF: // byte de preenchimento antes do marcador
			pos++
			continue
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8): // sem payload
			pos += 2
			continue
		case marker == 0xD9 || marker == 0xDA: // EOI / início dos dados da imagem
			return orientationNormal
		}

		length := int(binary.BigEndian.Uint16(content[pos+2:])) // inclui os 2 bytes do próprio campo
		if length < 2 || pos+2+length > len(content) {
			return orientationNormal
		}
		payload := content[pos+4 : pos+2+length]
		if marker == 0xE1 && bytes.HasPrefix(payload, exifSegmentPrefix) {
			return tiffOrientation(payload[len(exifSegmentPrefix):])
		}
		pos += 2 + length
	}
	return orientationNormal
}

// webpOrientation percorre os chunks RIFF do WebP até o chunk "EXIF". O
// tamanho do RIFF declarado no cabeçalho não é usado: só o buffer real.
func webpOrientation(content []byte) int {
	pos := 12
	for pos+8 <= len(content) {
		size := uint64(binary.LittleEndian.Uint32(content[pos+4:]))
		start := uint64(pos + 8)
		if size > uint64(len(content))-start {
			return orientationNormal
		}
		if string(content[pos:pos+4]) == "EXIF" {
			payload := content[start : start+size]
			// A especificação manda o TIFF direto, mas alguns escritores
			// gravam o prefixo "Exif\0\0" do JPEG.
			payload = bytes.TrimPrefix(payload, exifSegmentPrefix)
			return tiffOrientation(payload)
		}
		pos = int(start + size + size&1) // chunks são alinhados em 2 bytes
	}
	return orientationNormal
}

// tiffOrientation lê a tag de orientação no primeiro IFD de um bloco TIFF
// (cabeçalho de 8 bytes: ordem dos bytes, 42 e offset do IFD0).
func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return orientationNormal
	}
	var order binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return orientationNormal
	}
	if order.Uint16(tiff[2:]) != 42 {
		return orientationNormal
	}

	ifd := uint64(order.Uint32(tiff[4:]))
	if ifd < 8 || ifd > uint64(len(tiff))-2 {
		return orientationNormal
	}
	entries := uint64(order.Uint16(tiff[ifd:]))
	first := ifd + 2
	// A contagem declarada não é confiável: só as entradas que cabem no buffer.
	if fit := (uint64(len(tiff)) - first) / exifIFDEntrySize; entries > fit {
		entries = fit
	}

	for i := uint64(0); i < entries; i++ {
		entry := tiff[first+i*exifIFDEntrySize : first+(i+1)*exifIFDEntrySize]
		if order.Uint16(entry[0:]) != exifTagOrientation {
			continue
		}
		// Esperado: SHORT, 1 valor, guardado nos 2 primeiros bytes do campo de valor.
		if order.Uint16(entry[2:]) != exifTypeShort || order.Uint32(entry[4:]) != 1 {
			return orientationNormal
		}
		value := int(order.Uint16(entry[8:]))
		if value < orientationNormal || value > orientationMaxValue {
			return orientationNormal
		}
		return value
	}
	return orientationNormal
}

// applyOrientation devolve a imagem na posição correta para a orientação EXIF
// informada (1 a 8). Com 1 ou valor inválido devolve a própria imagem; senão,
// uma cópia NRGBA nova (largura e altura trocadas nas orientações 5 a 8).
func applyOrientation(img image.Image, orientation int) image.Image {
	if orientation <= orientationNormal || orientation > orientationMaxValue {
		return img
	}

	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := sw, sh
	if orientation >= 5 {
		dw, dh = sh, sw
	}

	// source devolve a coordenada (relativa à origem) do pixel de origem que
	// vai para (x, y) no destino.
	var source func(x, y int) (int, int)
	switch orientation {
	case 2:
		source = func(x, y int) (int, int) { return sw - 1 - x, y }
	case 3:
		source = func(x, y int) (int, int) { return sw - 1 - x, sh - 1 - y }
	case 4:
		source = func(x, y int) (int, int) { return x, sh - 1 - y }
	case 5:
		source = func(x, y int) (int, int) { return y, x }
	case 6:
		source = func(x, y int) (int, int) { return y, sh - 1 - x }
	case 7:
		source = func(x, y int) (int, int) { return sw - 1 - y, sh - 1 - x }
	default: // 8
		source = func(x, y int) (int, int) { return sw - 1 - y, x }
	}

	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			sx, sy := source(x, y)
			dst.SetNRGBA(x, y, color.NRGBAModel.Convert(img.At(b.Min.X+sx, b.Min.Y+sy)).(color.NRGBA))
		}
	}
	return dst
}
