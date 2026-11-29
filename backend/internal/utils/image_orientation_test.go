package utils

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// Cores dos quatro quadrantes da imagem de teste: o canto de cada uma diz
// para onde o quadrante foi depois da transformação.
var (
	quadRed    = color.NRGBA{R: 255, A: 255}
	quadGreen  = color.NRGBA{G: 255, A: 255}
	quadBlue   = color.NRGBA{B: 255, A: 255}
	quadYellow = color.NRGBA{R: 255, G: 255, A: 255}
)

// quadrantImage cria uma imagem w x h assimétrica: vermelho em cima à
// esquerda, verde em cima à direita, azul embaixo à esquerda, amarelo embaixo
// à direita.
func quadrantImage(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			switch {
			case y < h/2 && x < w/2:
				img.SetNRGBA(x, y, quadRed)
			case y < h/2:
				img.SetNRGBA(x, y, quadGreen)
			case x < w/2:
				img.SetNRGBA(x, y, quadBlue)
			default:
				img.SetNRGBA(x, y, quadYellow)
			}
		}
	}
	return img
}

func quadrantJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, quadrantImage(w, h), &jpeg.Options{Quality: 100}); err != nil {
		t.Fatalf("falha ao codificar JPEG: %v", err)
	}
	return buf.Bytes()
}

func quadrantPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, quadrantImage(w, h)); err != nil {
		t.Fatalf("falha ao codificar PNG: %v", err)
	}
	return buf.Bytes()
}

type byteOrderCase struct {
	name  string
	mark  string
	order binary.ByteOrder
}

var byteOrders = []byteOrderCase{
	{"little endian (II)", "II", binary.LittleEndian},
	{"big endian (MM)", "MM", binary.BigEndian},
}

// ifdEntry monta uma entrada de IFD de 12 bytes.
func (bo byteOrderCase) ifdEntry(tag, typ uint16, count uint32, value uint16) []byte {
	e := make([]byte, 12)
	bo.order.PutUint16(e[0:], tag)
	bo.order.PutUint16(e[2:], typ)
	bo.order.PutUint32(e[4:], count)
	bo.order.PutUint16(e[8:], value)
	return e
}

// tiff monta um bloco TIFF com o IFD0 no offset 8 e as entradas dadas; os
// campos do cabeçalho podem ser falseados para os testes de dado malformado.
func (bo byteOrderCase) tiff(ifdOffset uint32, count uint16, entries ...[]byte) []byte {
	b := make([]byte, 10)
	copy(b, bo.mark)
	bo.order.PutUint16(b[2:], 42)
	bo.order.PutUint32(b[4:], ifdOffset)
	bo.order.PutUint16(b[8:], count)
	for _, e := range entries {
		b = append(b, e...)
	}
	return append(b, 0, 0, 0, 0) // próximo IFD
}

func (bo byteOrderCase) orientationTIFF(value uint16) []byte {
	return bo.tiff(8, 1, bo.ifdEntry(exifTagOrientation, exifTypeShort, 1, value))
}

// app1 monta o segmento APP1 "Exif" com o TIFF dado.
func app1(tiff []byte) []byte {
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	return append(seg, payload...)
}

// spliceAfterSOI insere o segmento logo depois do SOI do JPEG.
func spliceAfterSOI(jpegBytes, segment []byte) []byte {
	out := append([]byte{}, jpegBytes[:2]...)
	out = append(out, segment...)
	return append(out, jpegBytes[2:]...)
}

// nearestQuadrant classifica a cor no quadrante de origem mais próximo.
func nearestQuadrant(c color.Color) string {
	n := color.NRGBAModel.Convert(c).(color.NRGBA)
	best, bestDist := "", 1<<30
	for name, q := range map[string]color.NRGBA{"R": quadRed, "G": quadGreen, "B": quadBlue, "Y": quadYellow} {
		dr, dg, db := int(n.R)-int(q.R), int(n.G)-int(q.G), int(n.B)-int(q.B)
		if d := dr*dr + dg*dg + db*db; d < bestDist {
			best, bestDist = name, d
		}
	}
	return best
}

// corners devolve os quadrantes (em cima-esq, em cima-dir, embaixo-esq,
// embaixo-dir) lidos no centro de cada metade da imagem decodificada.
func corners(img image.Image) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	at := func(x, y int) string { return nearestQuadrant(img.At(b.Min.X+x, b.Min.Y+y)) }
	return at(w/4, h/4) + at(3*w/4, h/4) + at(w/4, 3*h/4) + at(3*w/4, 3*h/4)
}

// decodeThumbnail decodifica a thumbnail WebP devolvida.
func decodeThumbnail(t *testing.T, thumb []byte) image.Image {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(thumb))
	if err != nil {
		t.Fatalf("falha ao decodificar a thumbnail: %v", err)
	}
	return img
}

// orientationCases: para a imagem 64x32 de quadrantes R G / B Y, o tamanho e os
// cantos esperados depois de cada uma das oito orientações.
var orientationCases = []struct {
	orientation int
	name        string
	w, h        int
	corners     string // em cima-esq, em cima-dir, embaixo-esq, embaixo-dir
}{
	{1, "sem transformação", 64, 32, "RGBY"},
	{2, "espelho horizontal", 64, 32, "GRYB"},
	{3, "rotação 180", 64, 32, "YBGR"},
	{4, "espelho vertical", 64, 32, "BYRG"},
	{5, "transposta", 32, 64, "RBGY"},
	{6, "rotação 90 horária", 32, 64, "BRYG"},
	{7, "transversa", 32, 64, "YGBR"},
	{8, "rotação 270 horária", 32, 64, "GYRB"},
}

func TestGenerateThumbnailAppliesJPEGOrientation(t *testing.T) {
	base := quadrantJPEG(t, 64, 32)
	for _, bo := range byteOrders {
		for _, tc := range orientationCases {
			t.Run(fmt.Sprintf("%s/%d %s", bo.name, tc.orientation, tc.name), func(t *testing.T) {
				content := spliceAfterSOI(base, app1(bo.orientationTIFF(uint16(tc.orientation))))

				thumb, mime, w, h, err := GenerateThumbnail(content, 512, 0)
				if err != nil {
					t.Fatalf("GenerateThumbnail: %v", err)
				}
				if mime != "image/webp" {
					t.Errorf("mime esperado image/webp, obtido %s", mime)
				}
				if w != tc.w || h != tc.h {
					t.Errorf("dimensões retornadas esperadas %dx%d, obtidas %dx%d", tc.w, tc.h, w, h)
				}
				img := decodeThumbnail(t, thumb)
				if got := img.Bounds(); got.Dx() != tc.w || got.Dy() != tc.h {
					t.Errorf("dimensões da thumbnail esperadas %dx%d, obtidas %dx%d", tc.w, tc.h, got.Dx(), got.Dy())
				}
				if got := corners(img); got != tc.corners {
					t.Errorf("cantos esperados %s, obtidos %s", tc.corners, got)
				}
			})
		}
	}
}

func TestGenerateThumbnailJPEGOrientationAfterResize(t *testing.T) {
	// 600x300 → long edge alvo 512 → 512x256; orientação 6 → 256x512.
	content := spliceAfterSOI(quadrantJPEG(t, 600, 300), app1(byteOrders[1].orientationTIFF(6)))

	thumb, _, w, h, err := GenerateThumbnail(content, 512, 0)
	if err != nil {
		t.Fatalf("GenerateThumbnail: %v", err)
	}
	if w != 256 || h != 512 {
		t.Errorf("dimensões esperadas 256x512, obtidas %dx%d", w, h)
	}
	if got := corners(decodeThumbnail(t, thumb)); got != "BRYG" {
		t.Errorf("cantos esperados BRYG, obtidos %s", got)
	}
}

func TestGenerateThumbnailJPEGWithoutUsableOrientationIsUnchanged(t *testing.T) {
	base := quadrantJPEG(t, 64, 32)
	le := byteOrders[0]
	cases := []struct {
		name    string
		content []byte
	}{
		{"sem EXIF", base},
		{"EXIF sem a tag de orientação", spliceAfterSOI(base, app1(le.tiff(8, 1, le.ifdEntry(0x010F, 2, 1, 0))))},
		{"orientação 1", spliceAfterSOI(base, app1(le.orientationTIFF(1)))},
		{"orientação 0", spliceAfterSOI(base, app1(le.orientationTIFF(0)))},
		{"orientação 9", spliceAfterSOI(base, app1(le.orientationTIFF(9)))},
		{"orientação 65535", spliceAfterSOI(base, app1(le.orientationTIFF(0xFFFF)))},
		{"offset do IFD fora do segmento", spliceAfterSOI(base, app1(le.tiff(0xFFFFFFFF, 1, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 6))))},
		{"contagem do IFD maior que o segmento", spliceAfterSOI(base, app1(le.tiff(8, 0xFFFF, le.ifdEntry(0x010F, 2, 1, 0))))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, w, h, err := GenerateThumbnail(tc.content, 512, 0)
			if err != nil {
				t.Fatalf("GenerateThumbnail: %v", err)
			}
			if w != 64 || h != 32 {
				t.Errorf("dimensões esperadas 64x32, obtidas %dx%d", w, h)
			}
		})
	}
}

func TestGenerateThumbnailNonJPEGInputsIgnoreOrientation(t *testing.T) {
	t.Run("png", func(t *testing.T) {
		thumb, _, w, h, err := GenerateThumbnail(quadrantPNG(t, 64, 32), 512, 0)
		if err != nil {
			t.Fatalf("GenerateThumbnail: %v", err)
		}
		if w != 64 || h != 32 {
			t.Errorf("dimensões esperadas 64x32, obtidas %dx%d", w, h)
		}
		if got := corners(decodeThumbnail(t, thumb)); got != "RGBY" {
			t.Errorf("cantos esperados RGBY, obtidos %s", got)
		}
	})
	t.Run("gif", func(t *testing.T) {
		_, _, w, h, err := GenerateThumbnail(makeGIF(t, 64, 32), 512, 0)
		if err != nil {
			t.Fatalf("GenerateThumbnail: %v", err)
		}
		if w != 64 || h != 32 {
			t.Errorf("dimensões esperadas 64x32, obtidas %dx%d", w, h)
		}
	})
}

// webpWithEXIF transforma um WebP simples (um chunk de imagem) em um WebP
// estendido: VP8X com a flag de EXIF, o chunk de imagem e o chunk EXIF.
func webpWithEXIF(t *testing.T, simple []byte, w, h int, exif []byte) []byte {
	t.Helper()
	if len(simple) < 20 || string(simple[12:16]) == "VP8X" {
		t.Fatalf("WebP simples esperado como base")
	}
	vp8x := make([]byte, 18)
	copy(vp8x, "VP8X")
	binary.LittleEndian.PutUint32(vp8x[4:], 10)
	vp8x[8] = 0x08 // flag EXIF
	// Largura e altura do canvas menos 1, em 24 bits little endian.
	vp8x[12], vp8x[13], vp8x[14] = byte(w-1), byte((w-1)>>8), byte((w-1)>>16)
	vp8x[15], vp8x[16], vp8x[17] = byte(h-1), byte((h-1)>>8), byte((h-1)>>16)

	chunk := []byte("EXIF\x00\x00\x00\x00")
	binary.LittleEndian.PutUint32(chunk[4:], uint32(len(exif)))
	chunk = append(chunk, exif...)
	if len(exif)%2 == 1 {
		chunk = append(chunk, 0)
	}

	body := append([]byte("WEBP"), vp8x...)
	body = append(body, simple[12:]...)
	body = append(body, chunk...)
	out := []byte("RIFF\x00\x00\x00\x00")
	binary.LittleEndian.PutUint32(out[4:], uint32(len(body)))
	return append(out, body...)
}

func TestGenerateThumbnailAppliesWebPOrientation(t *testing.T) {
	simple, _, _, _, err := GenerateThumbnail(quadrantPNG(t, 64, 32), 512, 0)
	if err != nil {
		t.Fatalf("falha ao gerar o WebP base: %v", err)
	}
	for _, bo := range byteOrders {
		t.Run(bo.name, func(t *testing.T) {
			content := webpWithEXIF(t, simple, 64, 32, bo.orientationTIFF(6))
			if got := imageOrientation(content); got != 6 {
				t.Fatalf("orientação lida esperada 6, obtida %d", got)
			}
			thumb, mime, w, h, err := GenerateThumbnail(content, 512, 0)
			if err != nil {
				t.Fatalf("GenerateThumbnail: %v", err)
			}
			if mime != "image/webp" {
				t.Errorf("mime esperado image/webp, obtido %s", mime)
			}
			if w != 32 || h != 64 {
				t.Errorf("dimensões esperadas 32x64, obtidas %dx%d", w, h)
			}
			if got := corners(decodeThumbnail(t, thumb)); got != "BRYG" {
				t.Errorf("cantos esperados BRYG, obtidos %s", got)
			}
			if imageOrientation(thumb) != 1 {
				t.Error("a thumbnail gerada não deve carregar orientação")
			}
		})
	}
}

func TestGenerateThumbnailOutputHasNoMetadata(t *testing.T) {
	content := spliceAfterSOI(quadrantJPEG(t, 64, 32), app1(byteOrders[0].orientationTIFF(6)))
	thumb, _, _, _, err := GenerateThumbnail(content, 512, 0)
	if err != nil {
		t.Fatalf("GenerateThumbnail: %v", err)
	}
	if bytes.Contains(thumb, []byte("EXIF")) || bytes.Contains(thumb, []byte("Exif")) {
		t.Error("a thumbnail não deve carregar chunk EXIF")
	}
	if got := imageOrientation(thumb); got != 1 {
		t.Errorf("a thumbnail não deve carregar orientação, obtida %d", got)
	}
}

func TestImageOrientationValid(t *testing.T) {
	le, be := byteOrders[0], byteOrders[1]
	otherTag := func(bo byteOrderCase) []byte { return bo.ifdEntry(0x010F, 2, 4, 0) }

	cases := []struct {
		name    string
		content []byte
		want    int
	}{
		{"little endian", jpegWithSegments(app1(le.orientationTIFF(6))), 6},
		{"big endian", jpegWithSegments(app1(be.orientationTIFF(8))), 8},
		{"tag depois de outras entradas", jpegWithSegments(app1(le.tiff(8, 2, otherTag(le), le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 3)))), 3},
		{"APP0 e XMP antes do Exif", jpegWithSegments(
			[]byte{0xFF, 0xE0, 0x00, 0x04, 'J', 'F'},
			[]byte{0xFF, 0xE1, 0x00, 0x08, 'h', 't', 't', 'p', ':', '/'},
			app1(le.orientationTIFF(5)),
		), 5},
		{"byte de preenchimento antes do marcador", jpegWithSegments(append([]byte{0xFF}, app1(le.orientationTIFF(2))...)), 2},
		{"marcador sem payload antes do Exif", jpegWithSegments(append([]byte{0xFF, 0x01}, app1(le.orientationTIFF(4))...)), 4},
		{"contagem do IFD maior que o buffer, tag presente", jpegWithSegments(app1(le.tiff(8, 0xFFFF, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 7)))), 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := imageOrientation(tc.content); got != tc.want {
				t.Errorf("orientação esperada %d, obtida %d", tc.want, got)
			}
		})
	}
}

// jpegWithSegments monta SOI + segmentos + SOS (o fim da busca por metadados).
func jpegWithSegments(segments ...[]byte) []byte {
	out := []byte{0xFF, 0xD8}
	for _, s := range segments {
		out = append(out, s...)
	}
	return append(out, 0xFF, 0xDA, 0x00, 0x02)
}

func TestImageOrientationMalformed(t *testing.T) {
	le := byteOrders[0]
	valid := le.orientationTIFF(6)

	truncatedTIFF := func(n int) []byte { return valid[:n] }
	badMark := append([]byte("XX"), valid[2:]...)
	badMagic := append([]byte{}, valid...)
	badMagic[2] = 43

	cases := []struct {
		name    string
		content []byte
	}{
		{"vazio", nil},
		{"só o SOI", []byte{0xFF, 0xD8}},
		{"marcador truncado", []byte{0xFF, 0xD8, 0xFF}},
		{"byte inesperado onde deveria haver marcador", []byte{0xFF, 0xD8, 0x00, 0x00, 0x00, 0x00}},
		{"tamanho do segmento menor que 2", []byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x01, 'E', 'x', 'i', 'f', 0, 0}},
		{"tamanho do segmento além do arquivo", append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF}, append([]byte("Exif\x00\x00"), valid...)...)},
		{"Exif depois do SOS é ignorado", append(jpegWithSegments(), app1(valid)...)},
		{"Exif depois do EOI é ignorado", append([]byte{0xFF, 0xD8, 0xFF, 0xD9}, app1(valid)...)},
		{"APP1 sem o prefixo Exif", jpegWithSegments([]byte{0xFF, 0xE1, 0x00, 0x04, 'a', 'b'})},
		{"TIFF vazio", jpegWithSegments(app1(nil))},
		{"TIFF só com 7 bytes", jpegWithSegments(app1(truncatedTIFF(7)))},
		{"TIFF sem a contagem do IFD", jpegWithSegments(app1(truncatedTIFF(8)))},
		{"TIFF com a contagem mas sem entradas", jpegWithSegments(app1(truncatedTIFF(10)))},
		{"TIFF com entrada cortada", jpegWithSegments(app1(truncatedTIFF(20)))},
		{"ordem de bytes inválida", jpegWithSegments(app1(badMark))},
		{"número mágico inválido", jpegWithSegments(app1(badMagic))},
		{"offset do IFD zero", jpegWithSegments(app1(le.tiff(0, 1, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 6))))},
		{"offset do IFD dentro do cabeçalho", jpegWithSegments(app1(le.tiff(4, 1, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 6))))},
		{"offset do IFD no limite do buffer", jpegWithSegments(app1(le.tiff(uint32(len(valid)), 1, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 6))))},
		{"offset do IFD enorme", jpegWithSegments(app1(le.tiff(0xFFFFFFFF, 1, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 6))))},
		{"contagem enorme sem a tag", jpegWithSegments(app1(le.tiff(8, 0xFFFF, le.ifdEntry(0x010F, 2, 4, 0))))},
		{"contagem zero", jpegWithSegments(app1(le.tiff(8, 0, le.ifdEntry(exifTagOrientation, exifTypeShort, 1, 6))))},
		{"tipo diferente de SHORT", jpegWithSegments(app1(le.tiff(8, 1, le.ifdEntry(exifTagOrientation, 4, 1, 6))))},
		{"mais de um valor", jpegWithSegments(app1(le.tiff(8, 1, le.ifdEntry(exifTagOrientation, exifTypeShort, 2, 6))))},
		{"valor 0", jpegWithSegments(app1(le.orientationTIFF(0)))},
		{"valor 9", jpegWithSegments(app1(le.orientationTIFF(9)))},
		{"valor 65535", jpegWithSegments(app1(le.orientationTIFF(0xFFFF)))},
		{"PNG", quadrantPNG(t, 8, 8)},
		{"GIF", makeGIF(t, 8, 8)},
		{"RIFF que não é WebP", append([]byte("RIFF\x04\x00\x00\x00WAVE"), 0, 0, 0, 0)},
		{"WebP sem chunk EXIF", append([]byte("RIFF\x04\x00\x00\x00WEBP"), []byte("VP8 \x00\x00\x00\x00")...)},
		{"WebP com chunk além do arquivo", append([]byte("RIFF\x04\x00\x00\x00WEBP"), []byte("EXIF\xFF\xFF\xFF\xFF")...)},
		{"WebP com chunk EXIF vazio", append([]byte("RIFF\x04\x00\x00\x00WEBP"), []byte("EXIF\x00\x00\x00\x00")...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := imageOrientation(tc.content); got != 1 {
				t.Errorf("orientação esperada 1, obtida %d", got)
			}
		})
	}
}

func TestImageOrientationWebPChunks(t *testing.T) {
	le := byteOrders[0]
	tiff := le.orientationTIFF(3)

	chunk := func(fourcc string, payload []byte) []byte {
		c := []byte(fourcc + "\x00\x00\x00\x00")
		binary.LittleEndian.PutUint32(c[4:], uint32(len(payload)))
		c = append(c, payload...)
		if len(payload)%2 == 1 {
			c = append(c, 0)
		}
		return c
	}
	riff := func(chunks ...[]byte) []byte {
		out := []byte("RIFF\x00\x00\x00\x00WEBP")
		for _, c := range chunks {
			out = append(out, c...)
		}
		return out
	}

	cases := []struct {
		name    string
		content []byte
		want    int
	}{
		{"EXIF direto", riff(chunk("EXIF", tiff)), 3},
		{"EXIF com prefixo Exif", riff(chunk("EXIF", append([]byte("Exif\x00\x00"), tiff...))), 3},
		{"EXIF depois de chunk de tamanho ímpar", riff(chunk("VP8 ", []byte{1, 2, 3}), chunk("EXIF", tiff)), 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := imageOrientation(tc.content); got != tc.want {
				t.Errorf("orientação esperada %d, obtida %d", tc.want, got)
			}
		})
	}
}

// Qualquer prefixo de um arquivo válido (truncamento em qualquer ponto) não
// pode causar panic nem devolver um valor fora de 1..8.
func TestImageOrientationTruncationNeverPanics(t *testing.T) {
	jpegBytes := jpegWithSegments(app1(byteOrders[1].orientationTIFF(6)))
	for n := 0; n <= len(jpegBytes); n++ {
		got := imageOrientation(jpegBytes[:n])
		if got < 1 || got > 8 {
			t.Fatalf("prefixo de %d bytes: orientação fora de 1..8: %d", n, got)
		}
	}
}

func TestApplyOrientationInvalidValuesReturnSameImage(t *testing.T) {
	img := quadrantImage(8, 4)
	for _, o := range []int{-1, 0, 1, 9, 100} {
		if got := applyOrientation(img, o); got != image.Image(img) {
			t.Errorf("orientação %d deveria devolver a própria imagem", o)
		}
	}
}

func TestApplyOrientationHonorsBoundsOrigin(t *testing.T) {
	// SubImage mantém a origem fora de (0,0): a transformação deve usar o
	// retângulo da subimagem, não o da imagem inteira.
	full := quadrantImage(16, 8)
	sub := full.SubImage(image.Rect(8, 0, 16, 8)) // metade direita: verde em cima, amarelo embaixo

	got := applyOrientation(sub, 6)
	if b := got.Bounds(); b.Dx() != 8 || b.Dy() != 8 || b.Min != (image.Point{}) {
		t.Fatalf("limites inesperados: %v", b)
	}
	// Rotação 90 horária: (em cima: verde / embaixo: amarelo) vira
	// (esquerda: amarelo / direita: verde).
	if left, right := nearestQuadrant(got.At(1, 4)), nearestQuadrant(got.At(6, 4)); left != "Y" || right != "G" {
		t.Errorf("esquerda/direita esperados Y/G, obtidos %s/%s", left, right)
	}
}

func TestApplyOrientationConvertsNonNRGBASources(t *testing.T) {
	// image.Decode de JPEG devolve YCbCr: o resultado deve sair em NRGBA com
	// as cores preservadas.
	decoded, err := jpeg.Decode(bytes.NewReader(quadrantJPEG(t, 32, 16)))
	if err != nil {
		t.Fatalf("falha ao decodificar JPEG: %v", err)
	}
	if _, ok := decoded.(*image.YCbCr); !ok {
		t.Fatalf("esperado *image.YCbCr, obtido %T", decoded)
	}
	got := applyOrientation(decoded, 3)
	if _, ok := got.(*image.NRGBA); !ok {
		t.Errorf("esperado *image.NRGBA, obtido %T", got)
	}
	if c := corners(got); c != "YBGR" {
		t.Errorf("cantos esperados YBGR, obtidos %s", c)
	}
}
