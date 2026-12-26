package service

import (
	"bytes"
	"container/list"
	"context"
	crand "crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/QuantumNous/new-api/common"
	"github.com/go-redis/redis/v8"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/gosmallcaps"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/f64"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// The captcha of the registration, forgot password and password login pages is
// a random code of letters and digits drawn as a PNG. It only slows automated
// requests down (a program still reads one now and then): each image allows a
// single guess, and the login lockout and the per-network limits do the rest.
const (
	// CaptchaTTL is how long an issued captcha can be answered.
	CaptchaTTL = 5 * time.Minute

	captchaRedisKeyPrefix = "new-api:captcha:v1:"
	captchaRedisTimeout   = 2 * time.Second
	// captchaMemoryMaxEntries bounds the pending answers kept without Redis
	// (about 20 MB at most); every password login needs one while the login
	// captcha is on.
	captchaMemoryMaxEntries = 100000

	// captchaLength is the number of characters of a code. The answer input
	// of the web (register-captcha-field.tsx) takes as many.
	captchaLength = 6
	// The characters of a code: only one of those that people take for each
	// other in a bent picture (0 O Q D, 1 I J L, 4 A, 7 T, E F, P R, H K N X Y,
	// U V W), and none of the letters that look like a digit of a code (B G S
	// Z). normalizeCaptchaAnswer reads the likeliest mistakes as the character
	// of the code.
	captchaLetters = "ACEHMPTWX"
	captchaDigits  = "235689"

	// The image is twice its 160x56 display size so it stays sharp on HiDPI
	// screens.
	captchaWidth    = 320
	captchaHeight   = 112
	captchaFontSize = 64
)

// Captcha is an issued challenge. Its answer stays on the server.
type Captcha struct {
	ID        string `json:"captcha_id"`
	Image     string `json:"image"`      // data:image/png;base64,...
	ExpiresIn int    `json:"expires_in"` // seconds
}

// newCaptchaRand returns the random source of one captcha. A *rand.Rand is not
// safe for concurrent use, so each captcha gets its own, seeded from
// crypto/rand. Tests replace it with a seeded source.
var newCaptchaRand = func() *rand.Rand {
	var seed [32]byte
	_, _ = crand.Read(seed[:])
	return rand.New(rand.NewChaCha8(seed))
}

// NewCaptcha issues a single-use captcha and keeps its answer for CaptchaTTL:
// in Redis when it is enabled, so any node can check it, otherwise in memory.
func NewCaptcha() (*Captcha, error) {
	r := newCaptchaRand()
	code := newCaptchaCode(r)
	picture, err := renderCaptchaPNG(r, code)
	if err != nil {
		return nil, err
	}
	id := common.GetUUID()
	if err := currentCaptchaStore().put(id, code); err != nil {
		return nil, err
	}
	return &Captcha{
		ID:        id,
		Image:     "data:image/png;base64," + base64.StdEncoding.EncodeToString(picture),
		ExpiresIn: int(CaptchaTTL / time.Second),
	}, nil
}

// VerifyCaptcha reports whether answer solves the captcha id. A check that
// names an existing captcha uses it up, right or wrong, so each image allows
// one guess. Store errors fail closed.
func VerifyCaptcha(id string, answer string) bool {
	if len(id) != 32 || strings.ContainsFunc(id, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
		return false
	}
	expected, found, err := currentCaptchaStore().take(id)
	if err != nil {
		common.SysError(common.LogText("captcha check failed: %v", err))
		return false
	}
	if !found {
		return false
	}
	return expected != "" && normalizeCaptchaAnswer(answer) == normalizeCaptchaAnswer(expected)
}

// IssueCaptchaForTest stores a captcha with a known answer in the current
// store and returns its id, so tests in other packages can solve it.
func IssueCaptchaForTest(answer string) string {
	id := common.GetUUID()
	if err := currentCaptchaStore().put(id, answer); err != nil {
		panic(err)
	}
	return id
}

// normalizeCaptchaAnswer drops spaces and ignores letter case. Full-width
// letters and digits, which Chinese input methods often produce, count as the
// plain ones, and a character that no code has as the one it looks like.
func normalizeCaptchaAnswer(answer string) string {
	return strings.Map(func(r rune) rune {
		if r >= '！' && r <= '～' {
			r -= '！' - '!'
		}
		if unicode.IsSpace(r) {
			return -1
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		switch r {
		case 'B':
			return '8'
		case 'G':
			return '6'
		case 'S':
			return '5'
		case 'Z':
			return '2'
		case '4':
			return 'A'
		case '7':
			return 'T'
		case 'K':
			return 'X'
		}
		return r
	}, answer)
}

// newCaptchaCode draws a code with one to three digits at random places, so
// every code mixes letters and digits.
func newCaptchaCode(r *rand.Rand) string {
	code := make([]byte, captchaLength)
	for i := range code {
		code[i] = captchaLetters[r.IntN(len(captchaLetters))]
	}
	for _, i := range r.Perm(captchaLength)[:1+r.IntN(3)] {
		code[i] = captchaDigits[r.IntN(len(captchaDigits))]
	}
	return string(code)
}

// captchaStore keeps issued answers. take removes the entry it finds, which
// makes every captcha single use.
type captchaStore interface {
	put(id string, answer string) error
	take(id string) (answer string, found bool, err error)
}

// captchaStoreForTest, when set, replaces the store chosen from the Redis
// settings. Tests use it instead of changing common.RedisEnabled and
// common.RDB, which background goroutines of other code read.
var captchaStoreForTest captchaStore

func currentCaptchaStore() captchaStore {
	if captchaStoreForTest != nil {
		return captchaStoreForTest
	}
	if common.RedisEnabled && common.RDB != nil {
		return redisCaptchaStore{client: common.RDB}
	}
	return memoryCaptchas
}

// captchaTakeScript reads and deletes an answer in one step. GETDEL would need
// Redis 6.2; a script works on every supported server.
const captchaTakeScript = `
local value = redis.call('GET', KEYS[1])
if value then
  redis.call('DEL', KEYS[1])
end
return value
`

// redisCaptchaStore shares answers between nodes.
type redisCaptchaStore struct {
	client *redis.Client
}

func (s redisCaptchaStore) put(id string, answer string) error {
	ctx, cancel := context.WithTimeout(context.Background(), captchaRedisTimeout)
	defer cancel()
	return s.client.Set(ctx, captchaRedisKeyPrefix+id, answer, CaptchaTTL).Err()
}

func (s redisCaptchaStore) take(id string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), captchaRedisTimeout)
	defer cancel()
	value, err := s.client.Eval(ctx, captchaTakeScript, []string{captchaRedisKeyPrefix + id}).Text()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// memoryCaptchaStore keeps answers in the process when Redis is off. Every
// entry lives CaptchaTTL, so insertion order is also expiry order: expired
// entries are dropped from the front, and past the size cap the oldest go.
type memoryCaptchaStore struct {
	mutex   sync.Mutex
	entries map[string]*list.Element
	order   *list.List // oldest first
	limit   int
	now     func() time.Time
}

type memoryCaptchaEntry struct {
	id        string
	answer    string
	expiresAt time.Time
}

var memoryCaptchas = newMemoryCaptchaStore(captchaMemoryMaxEntries, time.Now)

func newMemoryCaptchaStore(limit int, now func() time.Time) *memoryCaptchaStore {
	return &memoryCaptchaStore{entries: map[string]*list.Element{}, order: list.New(), limit: limit, now: now}
}

func (store *memoryCaptchaStore) put(id string, answer string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	now := store.now()
	for oldest := store.order.Front(); oldest != nil && !now.Before(oldest.Value.(*memoryCaptchaEntry).expiresAt); oldest = store.order.Front() {
		store.remove(oldest)
	}
	if existing, ok := store.entries[id]; ok {
		store.remove(existing)
	}
	// A flood evicts the oldest challenges; their users fetch a new image.
	for store.order.Len() >= store.limit {
		store.remove(store.order.Front())
	}
	store.entries[id] = store.order.PushBack(&memoryCaptchaEntry{id: id, answer: answer, expiresAt: now.Add(CaptchaTTL)})
	return nil
}

func (store *memoryCaptchaStore) take(id string) (string, bool, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	element, ok := store.entries[id]
	if !ok {
		return "", false, nil
	}
	store.remove(element)
	entry := element.Value.(*memoryCaptchaEntry)
	if !store.now().Before(entry.expiresAt) {
		return "", false, nil
	}
	return entry.answer, true, nil
}

// remove drops one entry. The caller holds the mutex.
func (store *memoryCaptchaStore) remove(element *list.Element) {
	store.order.Remove(element)
	delete(store.entries, element.Value.(*memoryCaptchaEntry).id)
}

// captchaCanvas draws one captcha image.
type captchaCanvas struct {
	r          *rand.Rand
	dst        *image.RGBA
	rasterizer *vector.Rasterizer
}

// renderCaptchaPNG draws the code and encodes it as PNG. People read the code
// easily; programs trip over the bands across it, inside which the code and
// its ground swap colours: no single colour or brightness is the code.
func renderCaptchaPNG(r *rand.Rand, code string) ([]byte, error) {
	canvas := &captchaCanvas{
		r:          r,
		dst:        image.NewRGBA(image.Rect(0, 0, captchaWidth, captchaHeight)),
		rasterizer: vector.NewRasterizer(captchaWidth, captchaHeight),
	}
	background := captchaHSV(r.Float64()*360, captchaRange(r, 0.05, 0.15), captchaRange(r, 0.93, 1))
	xdraw.Draw(canvas.dst, canvas.dst.Bounds(), image.NewUniform(background), image.Point{}, xdraw.Src)
	canvas.dots(72, 2, 60, 140, 0.8, 2.4)
	text, err := canvas.text(code)
	if err != nil {
		return nil, err
	}
	layer := canvas.swapBands(canvas.bend(text))
	xdraw.DrawMask(canvas.dst, canvas.dst.Bounds(), image.NewUniform(captchaInk(r)), image.Point{}, layer, image.Point{}, xdraw.Over)
	canvas.dots(36, 2, 200, 255, 0.8, 2)

	var encoded bytes.Buffer
	if err := captchaPNGEncoder.Encode(&encoded, canvas.dst); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

// text draws the code on a layer of its own, each character in a random font
// and through its own affine transform.
func (canvas *captchaCanvas) text(code string) (*image.Alpha, error) {
	const stretch = 1.25 // tall characters are easier to read
	r := canvas.r
	masks := make([]*image.Alpha, len(code))
	scales := make([]float64, len(code))
	gaps := make([]float64, len(code))
	total := 0.0
	for i := range code {
		mask, err := captchaGlyphMask(captchaGlyph{font: r.IntN(len(captchaFonts)), char: code[i]})
		if err != nil {
			return nil, err
		}
		masks[i] = mask
		scales[i] = captchaRange(r, 0.92, 1.08)
		gaps[i] = captchaRange(r, 4, 10)
		total += float64(mask.Bounds().Dx())*scales[i] + gaps[i]
	}
	layer := image.NewAlpha(canvas.dst.Bounds())
	fit := math.Min(1, (captchaWidth-24)/total) // shrink a code that would not fit
	x := (captchaWidth-total*fit)/2 + captchaRange(r, -6, 6)*fit
	for i, mask := range masks {
		scale := scales[i] * fit
		width, height := float64(mask.Bounds().Dx()), float64(mask.Bounds().Dy())
		theta := captchaRange(r, -0.15, 0.15) // about ±9 degrees
		shear := captchaRange(r, -0.2, 0.2)
		centerX := x + width*scale/2
		centerY := captchaHeight/2 + captchaRange(r, -7, 7)
		cos, sin := math.Cos(theta)*scale, math.Sin(theta)*scale
		// dst = translate(center) · rotate·scale·shear·stretch · translate(-size/2) · src
		a, b := cos, (-sin+cos*shear)*stretch
		c, d := sin, (cos+sin*shear)*stretch
		matrix := f64.Aff3{
			a, b, centerX - (a*width/2 + b*height/2),
			c, d, centerY - (c*width/2 + d*height/2),
		}
		xdraw.BiLinear.Transform(layer, matrix, mask, mask.Bounds(), xdraw.Over, nil)
		x += width*scale + gaps[i]*fit
	}
	return layer, nil
}

// bend shifts the columns of a layer up and down and its rows sideways, along
// one sine wave each.
func (canvas *captchaCanvas) bend(layer *image.Alpha) *image.Alpha {
	columns := captchaWave(canvas.r, captchaWidth, 100, 180)
	rows := captchaWave(canvas.r, captchaHeight, 60, 120)
	at := func(x, y int) float64 {
		if x < 0 || y < 0 || x >= captchaWidth || y >= captchaHeight {
			return 0
		}
		return float64(layer.Pix[y*layer.Stride+x])
	}
	bent := image.NewAlpha(layer.Bounds())
	for y := range captchaHeight {
		for x := range captchaWidth {
			fromX, fromY := float64(x)+rows[y], float64(y)+columns[x]
			left, top := math.Floor(fromX), math.Floor(fromY)
			fx, fy := fromX-left, fromY-top
			column, row := int(left), int(top)
			bent.Pix[y*bent.Stride+x] = uint8((at(column, row)*(1-fx)+at(column+1, row)*fx)*(1-fy) +
				(at(column, row+1)*(1-fx)+at(column+1, row+1)*fx)*fy)
		}
	}
	return bent
}

// captchaWave returns the shift of each of count rows or columns along a
// gentle sine wave of a random length between shortest and longest.
func captchaWave(r *rand.Rand, count int, shortest, longest float64) []float64 {
	amplitude, length, phase := captchaRange(r, 2.5, 4.2), captchaRange(r, shortest, longest), captchaRange(r, 0, 2*math.Pi)
	shifts := make([]float64, count)
	for i := range shifts {
		shifts[i] = amplitude * math.Sin(2*math.Pi*float64(i)/length+phase)
	}
	return shifts
}

// swapBands swaps the code and the ground around it inside slanted wavy bands,
// each about as wide as half a character.
func (canvas *captchaCanvas) swapBands(layer *image.Alpha) *image.Alpha {
	r := canvas.r
	length := captchaRange(r, 46, 62) // of a pair of bands
	slant := captchaRange(r, -0.8, 0.8)
	phase := captchaRange(r, 0, 2*math.Pi)
	bow, bowPhase := captchaRange(r, 6, 12), captchaRange(r, 0, 2*math.Pi)
	// One sine per column and per row, put together below for each pixel.
	var columnSin, columnCos [captchaWidth]float64
	for x := range columnSin {
		columnSin[x], columnCos[x] = math.Sincos(2 * math.Pi * float64(x) / length)
	}
	swapped := image.NewAlpha(layer.Bounds())
	for y := range captchaHeight {
		shift := slant*float64(y) + bow*math.Sin(2*math.Pi*float64(y)/70+bowPhase)
		rowSin, rowCos := math.Sincos(2*math.Pi*shift/length + phase)
		for x := range captchaWidth {
			// Scaled so the edge of a band is about one pixel wide.
			inside := (columnSin[x]*rowCos+columnCos[x]*rowSin)*length/(2*math.Pi) + 0.5
			inside = max(0, min(1, inside))
			covered := float64(layer.Pix[y*layer.Stride+x])
			swapped.Pix[y*swapped.Stride+x] = uint8(covered*(1-inside) + (255-covered)*inside)
		}
	}
	return swapped
}

// dots scatters count round dots in the given number of colour batches, one
// rasterizer pass per batch.
func (canvas *captchaCanvas) dots(count, batches int, alphaLow, alphaHigh, radiusLow, radiusHigh float64) {
	r := canvas.r
	const sides = 10
	for range batches {
		for range count / batches {
			centerX, centerY := captchaRange(r, 0, captchaWidth), captchaRange(r, 0, captchaHeight)
			radius := captchaRange(r, radiusLow, radiusHigh)
			canvas.rasterizer.MoveTo(float32(centerX+radius), float32(centerY))
			for i := 1; i <= sides; i++ {
				angle := 2 * math.Pi * float64(i) / sides
				canvas.rasterizer.LineTo(float32(centerX+radius*math.Cos(angle)), float32(centerY+radius*math.Sin(angle)))
			}
			canvas.rasterizer.ClosePath()
		}
		ink := captchaInk(r)
		ink.A = uint8(captchaRange(r, alphaLow, alphaHigh))
		canvas.paint(ink)
	}
}

// paint fills everything added to the rasterizer with ink and resets it.
func (canvas *captchaCanvas) paint(ink color.Color) {
	canvas.rasterizer.Draw(canvas.dst, canvas.dst.Bounds(), image.NewUniform(ink), image.Point{})
	canvas.rasterizer.Reset(captchaWidth, captchaHeight)
}

// captchaFonts are the typefaces the characters of a code are drawn in.
var captchaFonts = [][]byte{gobold.TTF, gobolditalic.TTF, gomonobold.TTF, gosmallcaps.TTF}

type captchaGlyph struct {
	font int // index in captchaFonts
	char byte
}

var (
	captchaFacesOnce sync.Once
	captchaFaces     []font.Face
	captchaFacesErr  error
	// captchaFacesMutex guards captchaFaces, which are not safe for concurrent
	// use. It is only taken when a glyph is not cached yet.
	captchaFacesMutex sync.Mutex
	captchaGlyphs     sync.Map // captchaGlyph -> *image.Alpha, never changed once stored
)

// captchaGlyphMask returns the tight alpha mask of glyph, rendering it on
// first use.
func captchaGlyphMask(glyph captchaGlyph) (*image.Alpha, error) {
	if mask, ok := captchaGlyphs.Load(glyph); ok {
		return mask.(*image.Alpha), nil
	}
	captchaFacesOnce.Do(func() {
		for _, source := range captchaFonts {
			parsed, err := opentype.Parse(source)
			if err != nil {
				captchaFacesErr = err
				return
			}
			face, err := opentype.NewFace(parsed, &opentype.FaceOptions{Size: captchaFontSize, DPI: 72, Hinting: font.HintingNone})
			if err != nil {
				captchaFacesErr = err
				return
			}
			captchaFaces = append(captchaFaces, face)
		}
	})
	if captchaFacesErr != nil {
		return nil, captchaFacesErr
	}
	captchaFacesMutex.Lock()
	defer captchaFacesMutex.Unlock()
	face := captchaFaces[glyph.font]
	bounds, _, ok := face.GlyphBounds(rune(glyph.char))
	if !ok {
		return nil, fmt.Errorf("captcha font has no glyph for %q", glyph.char)
	}
	minX, minY := bounds.Min.X.Floor(), bounds.Min.Y.Floor()
	maxX, maxY := bounds.Max.X.Ceil(), bounds.Max.Y.Ceil()
	mask := image.NewAlpha(image.Rect(0, 0, maxX-minX, maxY-minY))
	drawer := font.Drawer{Dst: mask, Src: image.Opaque, Face: face, Dot: fixed.P(-minX, -minY)}
	drawer.DrawString(string(rune(glyph.char)))
	stored, _ := captchaGlyphs.LoadOrStore(glyph, mask)
	return stored.(*image.Alpha), nil
}

// captchaInk is a dark, saturated colour of random hue for the code and the
// dots.
func captchaInk(r *rand.Rand) color.NRGBA {
	return captchaHSV(r.Float64()*360, captchaRange(r, 0.55, 0.9), captchaRange(r, 0.22, 0.45))
}

// captchaHSV converts a hue in degrees, a saturation and a value to an opaque
// colour.
func captchaHSV(hue, saturation, value float64) color.NRGBA {
	chroma := value * saturation
	x := chroma * (1 - math.Abs(math.Mod(hue/60, 2)-1))
	m := value - chroma
	var red, green, blue float64
	switch {
	case hue < 60:
		red, green, blue = chroma, x, 0
	case hue < 120:
		red, green, blue = x, chroma, 0
	case hue < 180:
		red, green, blue = 0, chroma, x
	case hue < 240:
		red, green, blue = 0, x, chroma
	case hue < 300:
		red, green, blue = x, 0, chroma
	default:
		red, green, blue = chroma, 0, x
	}
	return color.NRGBA{R: uint8((red + m) * 255), G: uint8((green + m) * 255), B: uint8((blue + m) * 255), A: 255}
}

func captchaRange(r *rand.Rand, low, high float64) float64 {
	return low + r.Float64()*(high-low)
}

// captchaPNGBuffers lets the encoder reuse its zlib writer and scanline
// buffers between images, which otherwise dominate the allocations.
type captchaPNGBuffers struct{ pool sync.Pool }

func (buffers *captchaPNGBuffers) Get() *png.EncoderBuffer {
	buffer, _ := buffers.pool.Get().(*png.EncoderBuffer)
	return buffer
}

func (buffers *captchaPNGBuffers) Put(buffer *png.EncoderBuffer) {
	buffers.pool.Put(buffer)
}

var captchaPNGEncoder = png.Encoder{CompressionLevel: png.BestSpeed, BufferPool: &captchaPNGBuffers{}}
