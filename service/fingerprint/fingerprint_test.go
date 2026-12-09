/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

package fingerprint

// This file holds the phase-1 tests of the model fingerprint audit: the
// statistics against 40-digit references, the probe parsers and verdict
// rules, the decision engine, canonical JSON and Merkle roots, the sealed
// storage, the direct executor against recorded upstream bodies, the probe
// bank, method versions, parameter profiles, and a registration run end to
// end with a fake reference source. Every random stream is seeded.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math"
	"math/big"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/cryptotest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/fingerprint/judge"
	"github.com/QuantumNous/new-api/service/fingerprint/probe"
	"github.com/QuantumNous/new-api/service/fingerprint/stats"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	sqlmysql "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/sumdb/note"
	"golang.org/x/mod/sumdb/tlog"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// referenceTolerance is the relative tolerance of every comparison with a
// reference value (the implementation is accurate to about 1e-13).
const referenceTolerance = 1e-9

// assertReference compares got with a reference value written as a decimal
// string ("NaN", "+Inf" and "-Inf" included): special values and zero must
// match exactly, anything else to referenceTolerance relative error.
func assertReference(t *testing.T, want string, got float64, msgAndArgs ...any) {
	t.Helper()
	w, err := strconv.ParseFloat(want, 64)
	require.NoError(t, err)
	switch {
	case math.IsNaN(w):
		assert.True(t, math.IsNaN(got), msgAndArgs...)
	case w == 0 || math.IsInf(w, 0):
		assert.Equal(t, w, got, msgAndArgs...)
	default:
		assert.InEpsilon(t, w, got, referenceTolerance, msgAndArgs...)
	}
}

// TestStatsReferenceValues checks the special functions, intervals and
// tests against references computed with mpmath at 40 digits (binomial
// sums in exact arithmetic, Pearson statistics as exact rationals); the
// inputs are the exact binary values written here.
func TestStatsReferenceValues(t *testing.T) {
	// ClopperPearsonUpper(k, n, conf): one-sided upper bound.
	cpUpper := []struct {
		k, n int
		conf float64
		want string
	}{
		{0, 300, 0.99, "1.52333478898418219343325012802e-2"},
		{0, 300, 0.95, "9.9360819444577092231807085792e-3"},
		{0, 300, 0.999999, "4.50074139784725121213115941322e-2"},
		{5, 60, 0.99, "2.04085117543708007100700810484e-1"},
		{5, 60, 0.95, "1.67263076425089683922434686363e-1"},
		{5, 60, 0.999999, "3.57804994036312753777663361162e-1"},
		{2, 33, 0.99, "2.31220701359266788074826111813e-1"},
		{2, 33, 0.95, "1.78734287597497614457131774787e-1"},
		{2, 33, 0.999999, "4.50590924514157188397187493421e-1"},
		{1, 40, 0.99, "1.54733071077867076428749189773e-1"},
		{1, 40, 0.95, "1.13188360944737535631274532277e-1"},
		{1, 40, 0.999999, "3.44733758218407721314632119266e-1"},
		{40, 40, 0.99, "1.0"},
		{40, 40, 0.95, "1.0"},
		{40, 40, 0.999999, "1.0"},
		{0, 100000, 0.99, "4.60506414965360504586325273568e-5"},
		{0, 100000, 0.95, "2.99568740194279493847486381511e-5"},
	}
	cpTwoSided := []struct {
		k, n   int
		conf   float64
		lo, hi string
	}{
		{0, 300, 0.99, "0", "1.75060154849863063484561046099e-2"},
		{0, 300, 0.95, "0", "1.22209746942935511025504716941e-2"},
		{5, 60, 0.99, "1.84197357727655642159227970609e-2", "2.18399356434804660286184727402e-1"},
		{5, 60, 0.95, "2.76133103374264066420442576134e-2", "1.83857783376585770297005053683e-1"},
		{2, 33, 0.99, "3.1797713064332255993657781963e-3", "2.5182577836696875758746402474e-1"},
		{2, 33, 0.95, "7.42583774225980306308296140251e-3", "2.0226431252635501198945634354e-1"},
		{1, 40, 0.99, "1.25305694174219451784963223664e-4", "1.71515328868093936891004502474e-1"},
		{1, 40, 0.95, "6.32744932049419528039245130885e-4", "1.31585858482765720778507205269e-1"},
		{40, 40, 0.99, "8.75939780470624324406311730695e-1", "1.0"},
		{40, 40, 0.95, "9.11902697121197629734522249515e-1", "1.0"},
		{0, 100000, 0.99, "0", "5.29817700819234045663773117201e-5"},
		{0, 100000, 0.95, "0", "3.6888114157924202879522569436e-5"},
	}
	wilson := []struct {
		k, n   int
		conf   float64
		lo, hi string
	}{
		{0, 300, 0.99, "0", "2.16377740256166159011511173643e-2"},
		{0, 300, 0.95, "0", "1.26429712245460337057915437563e-2"},
		{5, 60, 0.99, "2.82429800555797324255922333696e-2", "2.21399436299070622602590541036e-1"},
		{5, 60, 0.95, "3.61204566017307669687405312374e-2", "1.80689420183344104985481746283e-1"},
		{2, 33, 0.99, "1.1927815884042536376919944467e-2", "2.56393726823027373309842968665e-1"},
		{2, 33, 0.95, "1.67808830871918795883097105191e-2", "1.96062448086478096839864165857e-1"},
		{1, 40, 0.99, "2.94197323185567929727647209825e-3", "1.82217579600349509098732847312e-1"},
		{1, 40, 0.95, "4.42683150268140289060404640701e-3", "1.28813689634740888822825584594e-1"},
		{40, 40, 0.99, "8.57726786492415591162095453252e-1", "1.0"},
		{40, 40, 0.95, "9.12378398802713377143758283157e-1", "1.0"},
	}
	binomialTail := []struct {
		n, k int
		p    float64
		want string
	}{
		{1, 1, 1e-10, "1.0000000000000000364321973155e-10"},
		{2, 2, 0.99, "9.80099999999999982414067289938e-1"},
		{5, 4, 0.75, "6.328125e-1"},
		{10, 2, 0.25, "7.5597476959228515625e-1"},
		{10, 9, 0.1, "9.10000000000000449640324973188e-9"},
		{33, 2, 0.0152, "8.95146249605793518896260877239e-2"},
		{33, 16, 1e-10, "1.16680310813311570555775226798e-151"},
		{40, 1, 1e-10, "3.99999999220000015560878868451e-9"},
		{40, 4, 0.9999999999, "1.0"},
		{40, 39, 0.99, "9.3926337819379375833140308861e-1"},
		{60, 2, 0.9, "1.0"},
		{60, 30, 0.75, "9.99991624352367607948938757606e-1"},
		{100, 1, 0.75, "1.0"},
		{100, 33, 0.5, "9.99795611416286592398681401249e-1"},
		{100, 100, 0.75, "3.20720218538150381400384135656e-13"},
		{300, 30, 0.5, "1.0"},
		{300, 300, 0.1, "1.00000000000001665334536937749e-300"},
		{1000, 100, 0.05, "8.41025108487732789286381397847e-11"},
		{1000, 333, 0.05, "5.11087059101318335047367278622e-174"},
	}
	regIncBeta := []struct {
		a, b, x float64
		want    string
	}{
		{0.5, 0.5, 1e-300, "6.36619772367581351052091723425e-151"},
		{0.5, 5.0, 0.0001, "2.46060940452984383628636568139e-2"},
		{0.5, 301.0, 0.05, "9.99999972167376042500191043591e-1"},
		{1.0, 1.0, 0.45, "4.50000000000000011102230246252e-1"},
		{1.0, 10.0, 0.9, "9.99999999900000000000000222045e-1"},
		{1.0, 1000.0, 0.999, "1.0"},
		{2.0, 3.5, 0.001, "7.86188238182802276160438994564e-6"},
		{2.0, 100.0, 0.55, "1.0"},
		{3.5, 1.0, 1e-10, "1.00000000000000012751269060424e-35"},
		{3.5, 10.0, 0.7, "9.99621372944918878127154357957e-1"},
		{3.5, 10000.0, 0.05, "1.0"},
		{5.0, 3.5, 0.9999999999, "1.0"},
		{5.0, 301.0, 0.5, "1.0"},
		{10.0, 2.0, 0.001, "1.09900000000000022875451533011e-29"},
		{10.0, 30.0, 0.99, "1.0"},
		{30.0, 0.5, 0.45, "5.39125230669882575715831555153e-12"},
		{30.0, 10.0, 0.0001, "2.11730632261177100074936390526e-112"},
		{30.0, 1000.0, 0.9, "1.0"},
		{100.0, 3.5, 0.999, "9.99973710529418960713730102264e-1"},
		{100.0, 1000.0, 0.0001, "1.17177390896957164206522583792e-256"},
		{301.0, 3.5, 0.9999999999999998, "1.0"},
		{301.0, 10000.0, 0.1, "1.0"},
		{1000.0, 100.0, 0.9999999999, "1.0"},
		{10000.0, 301.0, 0.9999999999, "1.0"},
		{1000000.0, 1000000.0, 0.495, "1.03903563997645022737151682314e-45"},
	}
	invRegIncBeta := []struct {
		a, b, p float64
		want    string
	}{
		{0.5, 0.5, 1e-100, "2.46740110027233975336469388892e-200"},
		{0.5, 40.0, 1e-15, "1.97580536281356589251931854811e-32"},
		{1.0, 1.0, 1e-100, "1.0000000000000000199918998026e-100"},
		{1.0, 300.0, 1e-15, "3.33333333333333525346244403332e-18"},
		{2.0, 3.0, 1e-300, "4.08248290463863021481379713601e-151"},
		{2.0, 300.0, 0.999999, "5.40220459954397060837380312324e-2"},
		{5.0, 3.0, 0.99, "9.29196175670256986758973142248e-1"},
		{31.0, 0.5, 0.95, "9.99936066923487512352639994436e-1"},
		{31.0, 40.0, 0.5, "4.36021293486703754722979309779e-1"},
		{300.0, 1.0, 0.05, "9.90063918055542288028839897231e-1"},
		{300.0, 300.0, 0.005, "4.47544415420540208498044151053e-1"},
		{1000.0, 3.0, 1e-15, "9.59544684017743317809554898819e-1"},
	}
	regGamma := []struct {
		upper bool
		a, x  float64
		want  string
	}{
		{false, 0.5, 1e-300, "1.12837916709551258803423748971e-150"},
		{false, 1.0, 5.0, "9.93262053000914532903363951577e-1"},
		{false, 2.0, 1.0, "2.64241117657115356808952459677e-1"},
		{false, 3.0, 100.0, "1.0"},
		{false, 9.5, 1.0, "3.5845147786757051811024299473e-7"},
		{false, 10.0, 50.0, "9.99999999998740391540833909249e-1"},
		{false, 30.0, 1.0, "1.4330814167223182148213670581e-33"},
		{false, 50.0, 300.0, "1.0"},
		{false, 300.0, 330.0, "9.55109776129987032943965603844e-1"},
		{true, 0.5, 1e-300, "1.0"},
		{true, 1.0, 300.0, "5.14820022241201378115486192107e-131"},
		{true, 2.0, 20.0, "4.32842260712097143872847479833e-8"},
		{true, 5.0, 2.5, "8.91178018914151242348346468369e-1"},
		{true, 9.5, 300.0, "5.04675997396359687518357762895e-115"},
		{true, 15.0, 15.0, "4.65653708944009631583466988004e-1"},
		{true, 50.0, 1e-10, "1.0"},
		{true, 100.0, 110.00000000000001, "1.58278670060086771621115158064e-1"},
		{true, 1000.0, 1.5, "1.0"},
	}
	chiSquareSF := []struct {
		x    float64
		df   int
		want string
	}{
		{1e-10, 1, "9.99992021154392104327055989456e-1"},
		{300.0, 5, "1.00153023059578455461799147032e-62"},
		{5.0, 10, "8.91178018914151242348346468369e-1"},
		{300.0, 14, "1.18208218408908721999407473757e-55"},
		{9.5, 19, "9.64221570732356036167784615437e-1"},
		{1000.0, 23, "1.33541590368206267764393571263e-196"},
		{27.0, 28, "5.1824704170486285111937006705e-1"},
		{1000.0, 32, "1.71399752894238267061011908828e-189"},
		{36.0, 37, "5.15770120693203391766500031242e-1"},
		{300.0, 41, "4.13717573372106931786436773911e-41"},
		{45.0, 46, "5.14087802626828489574828062479e-1"},
		{1000.0, 50, "7.18870621551483503189471162345e-177"},
		{55.0, 55, "4.74636859188828066507773536504e-1"},
		{1000.0, 59, "3.84918780104196499990289578705e-171"},
	}
	normalQuantile := []struct {
		p    float64
		want string
	}{
		{1e-300, "-3.70470962993611992365470425049e+1"},
		{1e-100, "-2.12734535609653242941795170354e+1"},
		{1e-15, "-7.94134532617099677133013070579"},
		{0.001, "-3.09023230616781353535800457626"},
		{0.02425, "-1.97296105131188483760274814279"},
		{0.1, "-1.28155156554460043533451708968"},
		{0.49, "-2.50689082587110580326916255394e-2"},
		{0.5000000001, "2.50662848203035390222078884836e-10"},
		{0.9, "1.28155156554460059348744828852"},
		{0.99, "2.32634787404084076763718923689"},
		{0.9999999999, "6.36134088969742186415544178743"},
	}
	logGamma := []struct {
		x    float64
		want string
	}{
		{1e-300, "6.9077552789821370518033834457e+2"},
		{0.001, "6.90717888538385366168368145865"},
		{0.9999999990686774, "5.3757397985785731678730940771e-10"},
		{1.4616321449683622, "-1.21486290535849608095514557178e-1"},
		{2.01, "4.2600229070983458338064132788e-3"},
		{9.99, "1.2779315214350193360229203573e+1"},
		{100.0, "3.5913420536957539877604401046e+2"},
		{10000000000.0, "2.20258509288810581470041923123e+11"},
		{-1.5, "8.6004701537648101451093268167e-1"},
	}

	for _, c := range cpUpper {
		assertReference(t, c.want, stats.ClopperPearsonUpper(c.k, c.n, c.conf), "ClopperPearsonUpper(%d, %d, %v)", c.k, c.n, c.conf)
	}
	for _, c := range cpTwoSided {
		lo, hi := stats.ClopperPearson(c.k, c.n, c.conf)
		assertReference(t, c.lo, lo, "ClopperPearson(%d, %d, %v) lo", c.k, c.n, c.conf)
		assertReference(t, c.hi, hi, "ClopperPearson(%d, %d, %v) hi", c.k, c.n, c.conf)
	}
	for _, c := range wilson {
		lo, hi := stats.Wilson(c.k, c.n, c.conf)
		assertReference(t, c.lo, lo, "Wilson(%d, %d, %v) lo", c.k, c.n, c.conf)
		assertReference(t, c.hi, hi, "Wilson(%d, %d, %v) hi", c.k, c.n, c.conf)
	}
	for _, c := range binomialTail {
		assertReference(t, c.want, stats.BinomialUpperTail(c.n, c.k, c.p), "BinomialUpperTail(%d, %d, %v)", c.n, c.k, c.p)
	}
	for _, c := range regIncBeta {
		assertReference(t, c.want, stats.RegIncBeta(c.a, c.b, c.x), "RegIncBeta(%v, %v, %v)", c.a, c.b, c.x)
	}
	for _, c := range invRegIncBeta {
		assertReference(t, c.want, stats.InvRegIncBeta(c.a, c.b, c.p), "InvRegIncBeta(%v, %v, %v)", c.a, c.b, c.p)
	}
	for _, c := range regGamma {
		if c.upper {
			assertReference(t, c.want, stats.RegGammaQ(c.a, c.x), "RegGammaQ(%v, %v)", c.a, c.x)
		} else {
			assertReference(t, c.want, stats.RegGammaP(c.a, c.x), "RegGammaP(%v, %v)", c.a, c.x)
		}
	}
	for _, c := range chiSquareSF {
		assertReference(t, c.want, stats.ChiSquareSF(c.x, c.df), "ChiSquareSF(%v, %d)", c.x, c.df)
	}
	for _, c := range normalQuantile {
		assertReference(t, c.want, stats.NormalQuantile(c.p), "NormalQuantile(%v)", c.p)
	}
	for _, c := range logGamma {
		assertReference(t, c.want, stats.LogGamma(c.x), "LogGamma(%v)", c.x)
	}
	// Results below the smallest normal double: a correct value is 0 or
	// tiny, never a large relative error turned into a sizeable number.
	for _, got := range []float64{
		stats.RegIncBeta(10, 1000, 1e-100),
		stats.RegIncBeta(1000, 100, 0.01),
		stats.RegIncBeta(10000, 301, 0.0001),
		stats.RegGammaQ(100, 1400),
		stats.BinomialUpperTail(1000, 900, 0.01),
	} {
		assert.True(t, got >= 0 && got < 1e-300, "underflow result %v", got)
	}
}

// TestStatsTestsAndCombinations checks the 2×C chi-square test with its
// merge rules, the p-value combinations, Benjamini–Hochberg, the e-value
// calibrator and monitor, the mix estimate, softmax, the multinomial
// log-likelihood and type-7 quantiles against reference values.
func TestStatsTestsAndCombinations(t *testing.T) {
	pearson := []struct {
		ref, obs    []int
		minExpected float64
		stat        string
		df          int
		p           string
		merged      []int
	}{
		{[]int{30, 20, 10, 5, 3, 2}, []int{28, 22, 9, 6, 4, 1}, 5.0, "3.07744282335933878583606351301e-1", 4, "9.89308786227601360302894702335e-1", []int{4}},
		{[]int{150, 100, 30, 15, 5}, []int{5, 3, 1, 1, 0}, 5.0, "0", 1, "1.0", []int{1, 2, 3}},
		{[]int{300, 0, 0, 0}, []int{10, 0, 0, 0}, 5.0, "0", 0, "1.0", []int{1, 2}},
		{[]int{100, 100}, []int{50, 50}, 5.0, "0", 1, "1.0", []int{}},
		{[]int{100, 100}, []int{90, 10}, 5.0, "4.59330143540669856459330143541e+1", 1, "1.22366304357282666699321304867e-11", []int{}},
		{[]int{200, 50, 30, 20}, []int{2, 3, 3, 2}, 5.0, "0", 0, "1.0", []int{0, 1, 2}},
		{[]int{120, 90, 60, 20, 10, 0}, []int{4, 3, 2, 1, 0, 0}, 5.0, "0", 0, "1.0", []int{0, 1, 2, 3, 4}},
		{[]int{120, 90, 60, 20, 10, 0}, []int{40, 30, 20, 7, 3, 0}, 5.0, "0", 3, "1.0", []int{3, 4}},
		{[]int{0, 0, 0}, []int{1, 2, 3}, 5.0, "0", 0, "1.0", []int{}},
		{[]int{1, 2, 3}, []int{0, 0, 0}, 5.0, "0", 0, "1.0", []int{}},
		{[]int{10}, []int{10}, 5.0, "0", 0, "1.0", []int{}},
		{[]int{}, []int{}, 5.0, "0", 0, "1.0", []int{}},
		{[]int{300, 0}, []int{0, 10}, 5.0, "0", 0, "1.0", []int{0}},
		{[]int{150, 150, 0}, []int{0, 10, 0}, 5.0, "0", 0, "1.0", []int{0, 1}},
		{[]int{50, 40, 30, 20, 10, 5, 3, 2}, []int{10, 8, 6, 4, 2, 1, 1, 0}, 5.0, "0", 3, "1.0", []int{3, 4, 5, 6}},
		{[]int{50, 40, 30, 20, 10, 5, 3, 2}, []int{10, 8, 6, 4, 2, 1, 1, 0}, 0.0, "6.0e-1", 7, "9.9899174712835561105399424621e-1", []int{}},
		{[]int{50, 40, 30, 20, 10, 5, 3, 2}, []int{10, 8, 6, 4, 2, 1, 1, 0}, 1.0, "0", 6, "1.0", []int{6}},
		{[]int{280, 10, 5, 5}, []int{0, 0, 0, 10}, 5.0, "0", 0, "1.0", []int{0, 1, 2}},
		{[]int{10, 10, 10, 10, 260}, []int{10, 0, 0, 0, 0}, 1.5, "0", 0, "1.0", []int{0, 1, 2, 3}},
		{[]int{75, 75, 75, 75, 0}, []int{10, 0, 0, 0, 0}, 2.0, "2.73529411764705882352941176471e+1", 3, "4.96492332331519514107023044237e-6", []int{}},
		{[]int{1000, 900, 800, 700, 600, 500, 400, 300, 200, 100, 50}, []int{100, 95, 85, 66, 60, 52, 38, 33, 17, 12, 4}, 5.0, "1.55548215971341831814559530916", 9, "9.96713858488487977526964619176e-1", []int{9}},
		{[]int{3000, 1000, 500}, []int{1, 2, 997}, 5.0, "3.24136689900826766104650408457e+3", 2, "1.39997721805973048754753222787e-704", []int{}},
		{[]int{100, 80, 60, 2}, []int{30, 25, 20, 1}, 5.0, "1.38494986307288146222832335705e-1", 2, "9.33095716696875991440584801787e-1", []int{2}},
		{[]int{50, 50, 1}, []int{20, 20, 0}, 5.0, "2.80893280474928780604418590752e-3", 1, "9.57732412801165495048507501763e-1", []int{1}},
		{[]int{60, 40, 40, 3, 1}, []int{12, 8, 8, 0, 1}, 5.0, "2.60548446950528928407913443697e-3", 2, "9.98698105965543693343568631024e-1", []int{2, 3}},
	}
	for _, c := range pearson {
		got := stats.PearsonChiSquare2xC(c.ref, c.obs, c.minExpected)
		assertReference(t, c.stat, got.Stat, "Pearson stat %v %v", c.ref, c.obs)
		assertReference(t, c.p, got.P, "Pearson p %v %v", c.ref, c.obs)
		assert.Equal(t, c.df, got.DF, "Pearson df %v %v", c.ref, c.obs)
		assert.Equal(t, c.merged, got.Merged, "Pearson merged %v %v", c.ref, c.obs)
	}

	cauchy := []struct {
		ps   []float64
		clip float64
		want string
	}{
		{[]float64{0.5}, 1e-15, "5.0e-1"},
		{[]float64{0.01}, 1e-15, "1.00000000000000002081668171172e-2"},
		{[]float64{0.3, 0.7}, 1e-15, "4.9999999999999995759325396859e-1"},
		{[]float64{0.01, 0.02, 0.5}, 1e-15, "1.99868621346985075620096222104e-2"},
		{[]float64{1e-300}, 1e-15, "1.00000000000000007770539987666e-15"},
		{[]float64{1e-300}, 1e-300, "1.00000000000000002505909183521e-300"},
		{[]float64{1e-300, 1e-300}, 1e-300, "1.00000000000000002505909183521e-300"},
		{[]float64{1e-300, 0.5}, 1e-300, "2.00000000000000005011818367042e-300"},
		{[]float64{1e-20, 0.9, 0.99}, 1e-15, "3.00000000000032914089763249707e-15"},
		{[]float64{0.0, 0.5}, 1e-15, "2.0000000000000001554107997533e-15"},
		{[]float64{1.0, 0.5}, 1e-15, "9.99999999999998001598555674718e-1"},
		{[]float64{0.999999, 0.9999999}, 1e-15, "9.99999818181818268303806189542e-1"},
		{[]float64{0.2, 0.25, 0.26, 0.74, 0.75, 0.76}, 1e-15, "4.8348975998839798015295632578e-1"},
		{[]float64{0.001, 0.002, 0.003, 0.004}, 1e-15, "1.92000703419001236963100238e-3"},
		{[]float64{0.04, 0.6, 0.3}, 1e-15, "1.10187584818984208666965810881e-1"},
		{[]float64{1e-10, 0.8}, 1e-15, "2.00000000086480633901815776566e-10"},
		{[]float64{0.05, 0.05}, 1e-15, "5.00000000000000027755575615629e-2"},
		{[]float64{0.001, 0.9, 0.95, 0.97}, 1e-15, "4.26751230846755032250393303565e-3"},
		{[]float64{1e-08, 1e-06, 0.0001}, 1e-15, "2.97000297001273236251754488018e-8"},
		{[]float64{0.5, 0.5, 0.5, 0.5}, 1e-15, "5.0e-1"},
		{[]float64{1e-200, 0.999999}, 1e-300, "1.99999999999999996420052479817e-200"},
		{[]float64{0.12345, 0.6789, 0.01111, 0.4}, 1e-15, "4.11324766241977287963694941629e-2"},
		{[]float64{1e-14}, 1e-15, "9.9999999999999999881930935456e-15"},
		{[]float64{1.0}, 1e-15, "9.99999999999999000799277837359e-1"},
	}
	for _, c := range cauchy {
		assertReference(t, c.want, stats.CauchyCombine(c.ps, c.clip), "CauchyCombine(%v, %v)", c.ps, c.clip)
	}
	// The truncated combination raises nothing below hi: a p of 1 counts as
	// 0.99 (tan term about -31.8) instead of 1 - 1e-15 (about -3.2e14).
	truncated := []struct {
		ps     []float64
		lo, hi float64
		want   string
	}{
		{[]float64{1.0, 1e-14}, 1e-15, 0.99, "2.00000000000199933962169696577e-14"},
		{[]float64{1.0, 1e-06}, 1e-15, 0.99, "2.00019995416740180051688354348e-6"},
		{[]float64{1.0, 0.5}, 1e-15, 0.99, "9.8001970033594633543253990007e-1"},
		{[]float64{1.0, 1.0}, 1e-15, 0.99, "9.89999999999999991118215802999e-1"},
		{[]float64{0.999, 0.001}, 1e-15, 0.99, "2.22211301292042004970397058719e-3"},
		{[]float64{0.995, 0.02, 0.4}, 1e-15, 0.99, "9.39528827984699046839296906256e-1"},
		{[]float64{0.5, 0.3}, 1e-15, 0.99, "3.89085395867299317221581043705e-1"},
		{[]float64{0.3, 0.7}, 0, 1, "4.9999999999999995759325396859e-1"},
	}
	for _, c := range truncated {
		assertReference(t, c.want, stats.CauchyCombineClipped(c.ps, c.lo, c.hi), "CauchyCombineClipped(%v, %v, %v)", c.ps, c.lo, c.hi)
	}
	assert.Equal(t, stats.CauchyCombine([]float64{0.01, 0.02, 0.5}, 1e-15), stats.CauchyCombineClipped([]float64{0.01, 0.02, 0.5}, 1e-15, 1-1e-15))

	fisher := []struct {
		ps   []float64
		want string
	}{
		{[]float64{0.5}, "5.0e-1"},
		{[]float64{0.01}, "1.00000000000000002081668171172e-2"},
		{[]float64{1e-300}, "1.00000000000000002505909183521e-300"},
		{[]float64{1e-100, 0.5}, "1.15975828239982259164189376591e-98"},
		{[]float64{0.01, 0.02, 0.03}, "5.11854277264073559325250708181e-4"},
		{[]float64{1.0, 1.0}, "1.0"},
		{[]float64{0.0, 0.5}, "0"},
		{[]float64{0.9, 0.95, 0.99, 0.5}, "9.88432609522682202543750822468e-1"},
		{[]float64{0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05}, "7.34163417593699305159019547136e-6"},
		{[]float64{1e-10, 0.3, 0.7}, "6.88452360340282209948206064437e-9"},
		{[]float64{1e-150, 1e-150}, "6.91775527898213713902756248681e-298"},
		{[]float64{0.999999999, 1e-05}, "1.25129254534573042220199594845e-4"},
		{[]float64{0.3, 0.6, 0.9, 0.12, 0.47, 0.81, 0.05, 0.33}, "3.22661553906139141484339960222e-1"},
		{slices.Repeat([]float64{0.2}, 50), "1.07961020156906827986175617986e-4"},
		{slices.Repeat([]float64{0.5}, 300), "9.99999998763179935355840133436e-1"},
	}
	for _, c := range fisher {
		assertReference(t, c.want, stats.FisherCombine(c.ps), "FisherCombine(%v)", c.ps)
	}
	lineup := []struct {
		us   []float64
		want string
	}{
		{[]float64{0.1, 0.2, 0.3, 0.4}, "1.48345962294629496144819851513e-1"},
		{[]float64{0.9, 0.95, 0.85, 0.99}, "9.99623291381689533065637452304e-1"},
		{[]float64{0.5, 0.5, 0.5, 0.5}, "6.98029736758373359500428348602e-1"},
		{[]float64{0.01, 0.6, 0.3, 0.75}, "1.04653349554982326826996044686e-1"},
		{[]float64{1.0, 1.0, 1.0, 1.0}, "1.0"},
		{[]float64{0.2}, "2.00000000000000011102230246252e-1"},
		{[]float64{0.123, 0.456, 0.789, 0.321, 0.654, 0.987}, "6.69851407215163134767563057407e-1"},
	}
	for _, c := range lineup {
		assertReference(t, c.want, stats.LineupP(c.us), "LineupP(%v)", c.us)
	}

	bh := []struct {
		ps       []float64
		q        float64
		reject   []bool
		adjusted []string
	}{
		{[]float64{0.01, 0.04, 0.03, 0.005, 0.5}, 0.05, []bool{true, true, true, true, false}, []string{"2.5000000000000000520417042793e-2", "5.00000000000000010408340855861e-2", "4.99999999999999981496282922914e-2", "2.5000000000000000520417042793e-2", "5.0e-1"}},
		{[]float64{0.001, 0.008, 0.039, 0.041, 0.042, 0.06, 0.074, 0.205}, 0.05, []bool{true, true, false, false, false, false, false, false}, []string{"8.00000000000000016653345369377e-3", "3.20000000000000006661338147751e-2", "6.72000000000000041744385725906e-2", "6.72000000000000041744385725906e-2", "6.72000000000000041744385725906e-2", "7.99999999999999970394052676662e-2", "8.45714285714285672414445928423e-2", "2.04999999999999987787546729123e-1"}},
		{[]float64{0.5, 0.5, 0.5}, 0.05, []bool{false, false, false}, []string{"5.0e-1", "5.0e-1", "5.0e-1"}},
		{[]float64{0.01, 0.01, 0.01, 0.9}, 0.05, []bool{true, true, true, false}, []string{"1.33333333333333336108890894896e-2", "1.33333333333333336108890894896e-2", "1.33333333333333336108890894896e-2", "9.00000000000000022204460492503e-1"}},
		{[]float64{1e-300, 0.2, 0.049}, 0.1, []bool{true, false, true}, []string{"3.00000000000000007517727550563e-300", "2.00000000000000011102230246252e-1", "7.35000000000000028310687127941e-2"}},
		{[]float64{0.0, 1.0}, 0.05, []bool{true, false}, []string{"0", "1.0"}},
		{[]float64{0.04}, 0.05, []bool{true}, []string{"4.00000000000000008326672684689e-2"}},
		{[]float64{0.06}, 0.05, []bool{false}, []string{"5.99999999999999977795539507497e-2"}},
		{[]float64{0.02, 0.03, 0.04, 0.05, 0.06}, 0.05, []bool{false, false, false, false, false}, []string{"5.99999999999999977795539507497e-2", "5.99999999999999977795539507497e-2", "5.99999999999999977795539507497e-2", "5.99999999999999977795539507497e-2", "5.99999999999999977795539507497e-2"}},
		{[]float64{0.012, 0.024, 0.036, 0.048}, 0.05, []bool{true, true, true, true}, []string{"4.79999999999999963732714528912e-2", "4.79999999999999963732714528912e-2", "4.79999999999999963732714528912e-2", "4.80000000000000009992007221626e-2"}},
	}
	for _, c := range bh {
		reject, adjusted := stats.BenjaminiHochberg(c.ps, c.q)
		assert.Equal(t, c.reject, reject, "BenjaminiHochberg(%v, %v)", c.ps, c.q)
		require.Len(t, adjusted, len(c.adjusted))
		for i, want := range c.adjusted {
			assertReference(t, want, adjusted[i], "BenjaminiHochberg(%v, %v) adjusted[%d]", c.ps, c.q, i)
		}
	}

	eValues := []struct {
		p, kappa float64
		want     string
	}{
		{0.0, 0.5, "4.99999999999999993735227041198e+149"},
		{0.0, 1.0, "1.0"},
		{1e-310, 0.9, "8.99999999999986215481015663947e+29"},
		{1e-300, 0.1, "9.99999999999996198383488978607e+268"},
		{1e-100, 0.5, "4.99999999999999995002025049349e+49"},
		{1e-100, 1.0, "1.0"},
		{1e-10, 0.9, "8.99999999999999558776625181992"},
		{0.01, 0.1, "6.30957344480193256508848108453"},
		{0.2, 0.5, "1.11803398874989481717290991877"},
		{0.2, 1.0, "1.0"},
		{0.5, 0.9, "9.64596116282663856743797741416e-1"},
		{1.0, 0.1, "1.00000000000000005551115123126e-1"},
	}
	for _, c := range eValues {
		assertReference(t, c.want, stats.EValueFromP(c.p, c.kappa), "EValueFromP(%v, %v)", c.p, c.kappa)
	}
	monitor := []struct {
		prev, e float64
		want    string
	}{
		{0.0, 2.0, "2.0"},
		{0.5, 3.0, "3.0"},
		{1.0, 0.5, "5.0e-1"},
		{4.0, 0.25, "1.0"},
		{100.0, 1.5, "1.5e+2"},
		{1e+300, 10.0, "1.0000000000000000525047602552e+301"},
		{2.0, 0.0, "0"},
	}
	for _, c := range monitor {
		assertReference(t, c.want, stats.MonitorUpdate(c.prev, c.e), "MonitorUpdate(%v, %v)", c.prev, c.e)
	}
	mix := []struct {
		rbar, r0, g1 float64
		want         string
	}{
		{0.1, 0.0, 0.5, "2.00000000000000011102230246252e-1"},
		{0.3, 0.01, 0.6, "4.9152542372881355882369334215e-1"},
		{0.0, 0.02, 0.4, "0"},
		{0.9, 0.02, 0.4, "1.0"},
		{0.02, 0.02, 0.4, "0"},
		{0.25, 0.0002, 0.2601, "9.61138899576760300301725014132e-1"},
	}
	for _, c := range mix {
		assertReference(t, c.want, stats.MixEstimate(c.rbar, c.r0, c.g1), "MixEstimate(%v, %v, %v)", c.rbar, c.r0, c.g1)
	}

	softmax := []struct {
		logits []float64
		want   []string
	}{
		{[]float64{0.0}, []string{"1.0"}},
		{[]float64{1.0, 2.0, 3.0}, []string{"9.00305731703804579980221014845e-2", "2.44728471054797652472959618341e-1", "6.65240955774821889529018280175e-1"}},
		{[]float64{1000.0, 1001.0, 999.0}, []string{"2.44728471054797652472959618341e-1", "6.65240955774821889529018280175e-1", "9.00305731703804579980221014845e-2"}},
		{[]float64{-1000.0, -1001.0}, []string{"7.31058578630004879251159241822e-1", "2.68941421369995120748840758178e-1"}},
		{[]float64{0.0, 0.0, 0.0, 0.0}, []string{"2.5e-1", "2.5e-1", "2.5e-1", "2.5e-1"}},
		{[]float64{-745.0, 0.0}, []string{"2.82235073047193707635344008206e-324", "1.0"}},
		{[]float64{-3.2, 7.7, 0.1, 2.2, -50.0}, []string{"1.8373611002738082627081981917e-5", "9.9541543394336533667763998533e-1", "4.98157080785864624520952935701e-4", "4.06803536484606061521189281395e-3", "8.69386244347517741550377107802e-26"}},
		{[]float64{710.0, 0.0}, []string{"1.0", "4.47628622567512995608316070229e-309"}},
	}
	for _, c := range softmax {
		got := stats.Softmax(c.logits)
		require.Len(t, got, len(c.want))
		for i, want := range c.want {
			assertReference(t, want, got[i], "Softmax(%v)[%d]", c.logits, i)
		}
	}
	multinomial := []struct {
		counts, ref []int
		alpha       float64
		want        string
	}{
		{[]int{3, 2, 5}, []int{30, 20, 50}, 1.0, "-2.46514104926697512792513602731"},
		{[]int{10, 0, 0}, []int{0, 50, 50}, 1.0, "-4.63472898822963577076860231505e+1"},
		{[]int{0, 0, 0}, []int{1, 2, 3}, 1.0, "0"},
		{[]int{5, 5}, []int{100, 0}, 0.5, "-2.10367233462052455409574102571e+1"},
		{[]int{1, 2, 3, 4, 0}, []int{10, 20, 30, 40, 0}, 1.0, "-3.45496138011777785534682888333"},
		{[]int{7, 1, 0, 2}, []int{250, 30, 15, 5}, 1.0, "-5.5884962657483178400523972914"},
		{[]int{100, 50, 25, 25}, []int{300, 0, 0, 0}, 1.0, "-3.37686879567248855272271953898e+2"},
		{[]int{4, 6}, []int{4, 6}, 0.0, "-1.38300913937509567944860398984"},
	}
	for _, c := range multinomial {
		assertReference(t, c.want, stats.MultinomialLogLik(c.counts, c.ref, c.alpha), "MultinomialLogLik(%v, %v, %v)", c.counts, c.ref, c.alpha)
	}
	quantile := []struct {
		sorted []float64
		q      float64
		want   string
	}{
		{[]float64{1.0}, 0.0, "1.0"},
		{[]float64{1.0}, 0.25, "1.0"},
		{[]float64{1.0}, 0.9, "1.0"},
		{[]float64{1.0, 2.0}, 0.0, "1.0"},
		{[]float64{1.0, 2.0}, 0.3, "1.29999999999999998889776975375"},
		{[]float64{1.0, 2.0}, 0.9, "1.9000000000000000222044604925"},
		{[]float64{0.1, 0.2, 0.4, 0.8, 1.6}, 0.025, "1.10000000000000006661338147751e-1"},
		{[]float64{0.1, 0.2, 0.4, 0.8, 1.6}, 0.5, "4.00000000000000022204460492503e-1"},
		{[]float64{0.1, 0.2, 0.4, 0.8, 1.6}, 0.975, "1.5200000000000000133226762955"},
		{[]float64{-3.0, -1.0, 0.0, 0.5, 2.0, 7.5, 100.0}, 0.1, "-1.79999999999999993338661852249"},
		{[]float64{-3.0, -1.0, 0.0, 0.5, 2.0, 7.5, 100.0}, 0.5, "5.0e-1"},
		{[]float64{-3.0, -1.0, 0.0, 0.5, 2.0, 7.5, 100.0}, 1.0, "1.0e+2"},
		{[]float64{0.02, 0.08, 0.12, 0.29, 0.31, 0.44, 0.51, 0.57, 0.65, 0.76, 0.93}, 0.1, "8.0000000000000003885780586188e-2"},
		{[]float64{0.02, 0.08, 0.12, 0.29, 0.31, 0.44, 0.51, 0.57, 0.65, 0.76, 0.93}, 0.75, "6.09999999999999986677323704498e-1"},
	}
	for _, c := range quantile {
		assertReference(t, c.want, stats.Quantile(c.sorted, c.q), "Quantile(%v, %v)", c.sorted, c.q)
	}
}

// TestStatsEdgeCases pins the documented edge semantics the decision engine
// relies on: invalid input gives NaN, never a panic or a plausible number,
// and degenerate input gives the documented value.
func TestStatsEdgeCases(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	cases := []struct {
		name      string
		got, want float64
	}{
		{"RegIncBeta zero shape", stats.RegIncBeta(0, 1, 0.5), nan},
		{"RegIncBeta infinite shape", stats.RegIncBeta(inf, 3, 0.5), nan},
		{"RegIncBeta NaN x", stats.RegIncBeta(2, 3, nan), nan},
		{"RegIncBeta below the support is CDF 0", stats.RegIncBeta(2, 3, -0.5), 0},
		{"RegIncBeta above the support is CDF 1", stats.RegIncBeta(2, 3, 1.5), 1},
		{"InvRegIncBeta p=0", stats.InvRegIncBeta(2, 3, 0), 0},
		{"InvRegIncBeta p=1", stats.InvRegIncBeta(2, 3, 1), 1},
		{"InvRegIncBeta p>1", stats.InvRegIncBeta(2, 3, 1.1), nan},
		{"InvRegIncBeta quantile below the smallest double", stats.InvRegIncBeta(0.01, 1, 1e-300), 0},
		{"RegGammaP x=+Inf", stats.RegGammaP(2, inf), 1},
		{"RegGammaQ x=0", stats.RegGammaQ(2, 0), 1},
		{"RegGammaQ negative shape", stats.RegGammaQ(-1, 1), nan},
		{"ChiSquareSF df<1", stats.ChiSquareSF(1, 0), nan},
		{"ChiSquareSF x<=0", stats.ChiSquareSF(-5, 3), 1},
		{"ChiSquareSF x=+Inf", stats.ChiSquareSF(inf, 3), 0},
		{"BinomialUpperTail k<=0", stats.BinomialUpperTail(10, 0, 0.3), 1},
		{"BinomialUpperTail k>n", stats.BinomialUpperTail(10, 11, 0.3), 0},
		{"BinomialUpperTail p=0", stats.BinomialUpperTail(10, 3, 0), 0},
		{"BinomialUpperTail p>1", stats.BinomialUpperTail(10, 3, 1.5), nan},
		{"BinomialUpperTail n<0", stats.BinomialUpperTail(-1, 0, 0.3), nan},
		{"ClopperPearsonUpper k=n", stats.ClopperPearsonUpper(40, 40, 0.99), 1},
		{"ClopperPearsonUpper n=0", stats.ClopperPearsonUpper(0, 0, 0.99), 1},
		{"ClopperPearsonUpper k>n", stats.ClopperPearsonUpper(5, 4, 0.99), nan},
		{"ClopperPearsonUpper conf=1", stats.ClopperPearsonUpper(1, 4, 1), nan},
		{"NormalQuantile 0", stats.NormalQuantile(0), math.Inf(-1)},
		{"NormalQuantile 1", stats.NormalQuantile(1), inf},
		{"NormalQuantile 1/2", stats.NormalQuantile(0.5), 0},
		{"NormalQuantile outside [0,1]", stats.NormalQuantile(-0.1), nan},
		{"CauchyCombine empty", stats.CauchyCombine(nil, 1e-15), nan},
		{"CauchyCombine p outside [0,1]", stats.CauchyCombine([]float64{0.5, 1.5}, 1e-15), nan},
		{"CauchyCombine clip 1/2", stats.CauchyCombine([]float64{0.5}, 0.5), nan},
		{"CauchyCombine unclipped zero", stats.CauchyCombine([]float64{0, 0.5}, 0), 0},
		{"CauchyCombine unclipped zero and one", stats.CauchyCombine([]float64{0, 1}, 0), nan},
		{"CauchyCombineClipped empty", stats.CauchyCombineClipped(nil, 1e-15, 0.99), nan},
		{"CauchyCombineClipped lo 1/2", stats.CauchyCombineClipped([]float64{0.5}, 0.5, 0.99), nan},
		{"CauchyCombineClipped hi 1/2", stats.CauchyCombineClipped([]float64{0.5}, 1e-15, 0.5), nan},
		{"CauchyCombineClipped hi above 1", stats.CauchyCombineClipped([]float64{0.5}, 1e-15, 1.5), nan},
		{"CauchyCombineClipped NaN p", stats.CauchyCombineClipped([]float64{nan}, 1e-15, 0.99), nan},
		{"FisherCombine empty", stats.FisherCombine(nil), nan},
		{"FisherCombine a zero", stats.FisherCombine([]float64{0, 0.5}), 0},
		{"FisherCombine all one", stats.FisherCombine([]float64{1, 1, 1}), 1},
		{"FisherCombine NaN", stats.FisherCombine([]float64{0.5, nan}), nan},
		{"LineupP empty", stats.LineupP(nil), nan},
		{"EValueFromP NaN", stats.EValueFromP(nan, 0.5), nan},
		{"EValueFromP p>1", stats.EValueFromP(1.1, 0.5), nan},
		{"EValueFromP kappa 0", stats.EValueFromP(0.5, 0), nan},
		{"EValueFromP kappa>1", stats.EValueFromP(0.5, 1.5), nan},
		{"MonitorUpdate NaN", stats.MonitorUpdate(nan, 2), nan},
		{"MonitorUpdate negative e", stats.MonitorUpdate(1, -1), nan},
		{"MixEstimate g1=r0", stats.MixEstimate(0.1, 0.4, 0.4), nan},
		{"MixEstimate g1<r0", stats.MixEstimate(0.1, 0.4, 0.3), nan},
		{"MultinomialLogLik length mismatch", stats.MultinomialLogLik([]int{1, 2}, []int{1}, 1), nan},
		{"MultinomialLogLik negative count", stats.MultinomialLogLik([]int{1, -2}, []int{1, 1}, 1), nan},
		{"MultinomialLogLik zero probability", stats.MultinomialLogLik([]int{1, 2}, []int{3, 0}, 0), math.Inf(-1)},
		{"MultinomialLogLik no categories", stats.MultinomialLogLik(nil, nil, 1), 0},
		{"Quantile empty", stats.Quantile(nil, 0.5), nan},
		{"Quantile q>1", stats.Quantile([]float64{1, 2}, 1.1), nan},
		{"Quantile equal infinite neighbours", stats.Quantile([]float64{math.Inf(-1), math.Inf(-1), 3}, 0.25), math.Inf(-1)},
	}
	for _, c := range cases {
		if math.IsNaN(c.want) {
			assert.True(t, math.IsNaN(c.got), "%s: want NaN, got %v", c.name, c.got)
			continue
		}
		assert.Equal(t, c.want, c.got, c.name)
	}

	intervals := []struct {
		name           string
		interval       func() (float64, float64)
		wantLo, wantHi float64
	}{
		{"ClopperPearson n=0", func() (float64, float64) { return stats.ClopperPearson(0, 0, 0.95) }, 0, 1},
		{"ClopperPearson k>n", func() (float64, float64) { return stats.ClopperPearson(1, 0, 0.95) }, nan, nan},
		{"ClopperPearson conf=1", func() (float64, float64) { return stats.ClopperPearson(1, 4, 1) }, nan, nan},
		{"Wilson n=0", func() (float64, float64) { return stats.Wilson(0, 0, 0.95) }, 0, 1},
		{"Wilson conf NaN", func() (float64, float64) { return stats.Wilson(1, 4, nan) }, nan, nan},
	}
	for _, c := range intervals {
		lo, hi := c.interval()
		if math.IsNaN(c.wantLo) {
			assert.True(t, math.IsNaN(lo) && math.IsNaN(hi), "%s: got (%v, %v)", c.name, lo, hi)
			continue
		}
		assert.Equal(t, [2]float64{c.wantLo, c.wantHi}, [2]float64{lo, hi}, c.name)
	}

	// Rows of different lengths or a negative count cannot be tested.
	for _, rows := range [][2][]int{{{1, 2}, {1}}, {{1, -2}, {1, 2}}} {
		got := stats.PearsonChiSquare2xC(rows[0], rows[1], 5)
		assert.True(t, math.IsNaN(got.P), "%v", rows)
		assert.Zero(t, got.DF)
		assert.NotNil(t, got.Merged)
	}

	// Invalid p-values count towards m as p = 1, are never rejected and have
	// no adjusted value.
	reject, adjusted := stats.BenjaminiHochberg([]float64{0.001, nan, 0.002, -1}, 0.05)
	assert.Equal(t, []bool{true, false, true, false}, reject)
	assert.InEpsilon(t, 0.004, adjusted[0], referenceTolerance)
	assert.InEpsilon(t, 0.004, adjusted[2], referenceTolerance)
	assert.True(t, math.IsNaN(adjusted[1]) && math.IsNaN(adjusted[3]))

	assert.Equal(t, []float64{}, stats.Softmax(nil))
	nanSoftmax := stats.Softmax([]float64{nan, 1})
	assert.True(t, math.IsNaN(nanSoftmax[0]) && math.IsNaN(nanSoftmax[1]))
	assert.Equal(t, []float64{0.5, 0, 0.5}, stats.Softmax([]float64{inf, 1, inf}))
}

// TestPermutationChiSquare checks the FC question test: Pearson's X² over
// the non-empty columns without merging, a Monte Carlo p-value conditional
// on both margins that agrees with the exact conditional p-value (enumerated
// in exact arithmetic), the documented draw order, and validity under the
// null hypothesis with an audit's sample sizes (10 answers against 300): the
// p-values are close to uniform and never smaller than uniform beyond
// sampling noise.
func TestPermutationChiSquare(t *testing.T) {
	const draws = 19999
	exact := []struct {
		ref, obs []int
		stat     string
		df       int
		p        float64
	}{
		{[]int{5, 3, 2}, []int{0, 1, 3}, "4.445", 2, 131.0 / 1001},
		{[]int{40, 30, 20, 10}, []int{1, 2, 3, 4}, "9.3709759884865929404635661263445", 3, 0.021786912318914767},
		{[]int{3, 0, 1}, []int{1, 0, 3}, "2", 1, 17.0 / 35},
	}
	for _, c := range exact {
		got := stats.PermutationChiSquare2xC(c.ref, c.obs, draws, stats.NewSeededRand(1))
		assertReference(t, c.stat, got.Stat, "%v %v", c.ref, c.obs)
		assert.Equal(t, c.df, got.DF, "empty columns are dropped")
		assert.Equal(t, []int{}, got.Merged)
		assert.InDelta(t, c.p, got.P, 4*math.Sqrt(c.p*(1-c.p)/draws), "%v %v", c.ref, c.obs)
		atLeast := got.P*(draws+1) - 1
		assert.InDelta(t, math.Round(atLeast), atLeast, 1e-6, "p = (1 + count)/(B + 1)")
		assert.Equal(t, got, stats.PermutationChiSquare2xC(c.ref, c.obs, draws, stats.NewSeededRand(1)), "reproducible from the seed")
	}
	pearson := stats.PearsonChiSquare2xC([]int{100, 100}, []int{90, 10}, 0)
	got := stats.PermutationChiSquare2xC([]int{100, 100}, []int{90, 10}, 99, stats.NewSeededRand(1))
	assert.InEpsilon(t, pearson.Stat, got.Stat, referenceTolerance)
	assert.Equal(t, 0.01, got.P, "no draw is as extreme as a table whose asymptotic p is 1e-11")

	// Draw order: pooled answers [0 0 1]; each draw swaps position 0 with
	// position r.IntN(3) of the array the previous draw left. Both draws
	// observe column 1, as extreme as the observed row, so p = 3/3; an array
	// reset between draws would observe column 0 in the second.
	scripted := &scriptedRand{ints: []int{2, 0}}
	got = stats.PermutationChiSquare2xC([]int{2, 0}, []int{0, 1}, 2, scripted)
	assert.Equal(t, 1.0, got.P)
	assert.Equal(t, []string{"IntN(3)", "IntN(3)"}, scripted.calls)

	scripted = &scriptedRand{}
	for name, c := range map[string][2][]int{
		"no audit answer":     {{5, 5}, {0, 0}},
		"no reference answer": {{0, 0}, {3, 2}},
		"one category":        {{300, 0}, {10, 0}},
	} {
		assert.Equal(t, stats.ChiSquareResult{P: 1, Merged: []int{}}, stats.PermutationChiSquare2xC(c[0], c[1], 99, scripted), name)
	}
	assert.Empty(t, scripted.calls, "an untestable table draws nothing")
	for name, got := range map[string]stats.ChiSquareResult{
		"length mismatch": stats.PermutationChiSquare2xC([]int{1, 2}, []int{1}, 99, stats.NewSeededRand(1)),
		"negative count":  stats.PermutationChiSquare2xC([]int{1, -2}, []int{1, 2}, 99, stats.NewSeededRand(1)),
		"no draws":        stats.PermutationChiSquare2xC([]int{5, 5}, []int{3, 2}, 0, stats.NewSeededRand(1)),
		"nil rand":        stats.PermutationChiSquare2xC([]int{5, 5}, []int{3, 2}, 99, nil),
	} {
		assert.True(t, math.IsNaN(got.P), name)
		assert.Zero(t, got.DF, name)
	}

	// Null hypothesis: 300 reference and 10 audit answers from one
	// distribution, as in an honest audit.
	rng := stats.NewSeededRand(7)
	probs := []float64{0.5, 0.3, 0.15, 0.05}
	const tables = 2000
	levels := []float64{0.01, 0.05, 0.1, 0.25, 0.5}
	below := make([]int, len(levels))
	tested := 0
	for range tables {
		ref, obs := make([]int, len(probs)), make([]int, len(probs))
		for i := range 310 {
			u, c := rng.Float64(), 0
			for c < len(probs)-1 && u >= probs[c] {
				u -= probs[c]
				c++
			}
			if i < 300 {
				ref[c]++
			} else {
				obs[c]++
			}
		}
		got := stats.PermutationChiSquare2xC(ref, obs, 999, rng)
		if got.DF == 0 {
			continue
		}
		tested++
		for i, level := range levels {
			if got.P <= level {
				below[i]++
			}
		}
	}
	require.Equal(t, tables, tested)
	for i, level := range levels {
		rate := float64(below[i]) / tables
		noise := 3 * math.Sqrt(level*(1-level)/tables)
		assert.LessOrEqual(t, rate, level+noise, "P(p ≤ %v) is at most %v", level, level)
		assert.GreaterOrEqual(t, rate, level-noise-0.02, "P(p ≤ %v) is close to %v", level, level)
	}
}

// TestStatsBlockBootstrap pins the seeded draw order of the block bootstrap
// (so a stored calibration report can be reproduced) and checks that whole
// blocks are resampled, which is what keeps sticky routing from making the
// substitution-rate interval too narrow (spec §9.6).
func TestStatsBlockBootstrap(t *testing.T) {
	blocks := [][]float64{{1, 0, 0}, {0}, {1, 1}, {0, 0, 0, 1}, {1}, {0, 1}, {0, 0}, {1, 0, 1}, {0}, {0, 0, 1, 1}}
	mean := func(xs []float64) float64 {
		var sum float64
		for _, x := range xs {
			sum += x
		}
		return sum / float64(len(xs))
	}
	golden := []struct {
		seed   uint64
		b      int
		conf   float64
		lo, hi float64
	}{
		{42, 1000, 0.95, 0.26657894736842114, 0.61919642857142843},
		{7, 200, 0.9, 0.27946153846153848, 0.59090909090909094},
		{0, 1, 0.5, 0.5, 0.5},
	}
	for _, c := range golden {
		lo, hi := stats.BlockBootstrap(blocks, mean, c.b, c.conf, stats.NewSeededRand(c.seed))
		assert.Equal(t, [2]float64{c.lo, c.hi}, [2]float64{lo, hi}, "seed %d", c.seed)
	}
	r := stats.NewSeededRand(42)
	assert.Equal(t, []any{4, 9, 719, 0.33946047631701393}, []any{r.IntN(10), r.IntN(10), r.IntN(1000), r.Float64()})

	// Two blocks of 50 identical answers: a replicate holds 0, 1 or 2 copies
	// of the "1" block, so the 95% interval spans [0, 1]; resampling single
	// answers would give about 0.5 ± 0.1.
	clustered := [][]float64{slices.Repeat([]float64{1}, 50), slices.Repeat([]float64{0}, 50)}
	lo, hi := stats.BlockBootstrap(clustered, mean, 1000, 0.95, stats.NewSeededRand(3))
	assert.Equal(t, [2]float64{0, 1}, [2]float64{lo, hi})

	lo, hi = stats.BlockBootstrap(blocks, func([]float64) float64 { return math.NaN() }, 10, 0.95, stats.NewSeededRand(1))
	assert.True(t, math.IsNaN(lo) && math.IsNaN(hi), "a NaN replicate fails the interval")
	lo, hi = stats.BlockBootstrap(nil, mean, 10, 0.95, stats.NewSeededRand(1))
	assert.True(t, math.IsNaN(lo) && math.IsNaN(hi), "no blocks")
}

// mustDomain returns a KBF domain of the probe package.
func mustDomain(t *testing.T, id string) probe.KBFDomain {
	t.Helper()
	d, ok := probe.KBFDomainByID(id)
	require.True(t, ok, id)
	return d
}

// TestParseNumericAnswer checks the strict KBF answer grammar: exactly one
// plain number, and anything else invalid rather than guessed (phase-0
// report §6.4), then the domain's integer, range and precision rules.
func TestParseNumericAnswer(t *testing.T) {
	height := mustDomain(t, "building_height_m")
	chromosomes := mustDomain(t, "chromosome_2n")
	year := mustDomain(t, "town_founding_year")
	boiling := mustDomain(t, "boiling_point_c")
	constant := mustDomain(t, "physical_constant")
	cases := []struct {
		domain probe.KBFDomain
		text   string
		valid  bool
		value  float64
		norm   string
		sig    int
		reason string
	}{
		{height, "300", true, 300, "300", 3, ""},
		{height, "  300.  ", true, 300, "300", 3, ""},
		{height, "300 m", false, 0, "", 0, probe.ReasonFormat},
		{height, "approximately 300", false, 0, "", 0, probe.ReasonFormat},
		{height, "~300", false, 0, "", 0, probe.ReasonFormat},
		{height, "1 (wait, see below)", false, 0, "", 0, probe.ReasonFormat},
		{height, "12 or 13", false, 0, "", 0, probe.ReasonFormat},
		{height, "12-13", false, 0, "", 0, probe.ReasonFormat},
		{height, "Answer: 42", false, 0, "", 0, probe.ReasonFormat},
		{height, "**42**", false, 0, "", 0, probe.ReasonFormat},
		{height, "١٢٣", false, 0, "", 0, probe.ReasonFormat},
		{height, "", false, 0, "", 0, probe.ReasonEmpty},
		{height, strings.Repeat("1", 70), false, 0, "", 0, probe.ReasonTooLong},
		{boiling, "2,170", true, 2170, "2170", 4, ""},
		{boiling, "1 234.5", true, 1234.5, "1234.5", 5, ""},
		{boiling, "1,23", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "0,500", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "1234,567", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "1,234 567", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "5..", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "1.2e3", true, 1200, "1200", 2, ""},
		{boiling, ".5", true, 0.5, "0.5", 1, ""},
		{boiling, "-0", true, 0, "0", 1, ""},
		{height, "2,170", false, 2170, "2170", 4, probe.ReasonRange},
		{year, "−5", true, -5, "-5", 1, ""},
		{year, "1850.0", true, 1850, "1850", 5, ""},
		{chromosomes, "+42", true, 42, "42", 2, ""},
		{chromosomes, "46.5", false, 46.5, "46.5", 3, probe.ReasonNotInteger},
		{chromosomes, "1700", false, 1700, "1700", 4, probe.ReasonRange},
		{constant, "6.62607015×10^-34", true, 6.62607015e-34, "6.62607015e-34", 9, ""},
		{constant, "1.602176634 × 10⁻¹⁹", true, 1.602176634e-19, "0.0000000000000000001602176634", 10, ""},
		{constant, "6.02214076*10^(23)", true, 6.02214076e23, "602214076000000000000000", 9, ""},
		{constant, "6.626 x 10^-34", false, 6.626e-34, "6.626e-34", 4, probe.ReasonSigDigits},
		{constant, "5.29177e-11", false, 5.29177e-11, "0.0000000000529177", 6, probe.ReasonSigDigits},
		{constant, "6.626 070 15e-34", true, 6.62607015e-34, "6.62607015e-34", 9, ""},
		{constant, "9.109 383 7015 × 10^-31", true, 9.1093837015e-31, "9.1093837015e-31", 11, ""},
		{boiling, "1 234.567 8", true, 1234.5678, "1234.5678", 8, ""},
		{boiling, "1,234.567 8", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "1.23 456", false, 0, "", 0, probe.ReasonFormat},
		{boiling, "1.234 56789", false, 0, "", 0, probe.ReasonFormat},
		{constant, "1e-400", false, 0, "", 0, probe.ReasonRange},
		{constant, "1e400", false, 0, "", 0, probe.ReasonRange},
		{constant, "1e12345", false, 0, "", 0, probe.ReasonFormat},
	}
	for _, c := range cases {
		got := probe.ParseNumericAnswer(c.text, c.domain)
		want := probe.ParsedNumber{Value: c.value, Norm: c.norm, SigDigits: c.sig, Valid: c.valid, Reason: c.reason}
		assert.Equal(t, want, got, "%s %q", c.domain.ID, c.text)
	}
	// The question asks for the precision the rule requires, so a rounded
	// answer is not merely a habit of the answering model.
	assert.Equal(t, "What is the CODATA 2018 recommended value of the Bohr radius in m? Give all significant digits of the recommended value, using e-notation for very large or very small values. Answer with the number only.",
		probe.RenderKBFQuestion(constant, "the Bohr radius in m"))
}

// TestParseKBFMulti checks the numbered multi-question replies: any line
// that is not a numbered answer can revise any answer, so it voids them all
// (phase-0 report §6.4); a question answered twice or not at all is invalid.
func TestParseKBFMulti(t *testing.T) {
	d := mustDomain(t, "chromosome_2n")
	domains := []probe.KBFDomain{d, d, d}
	valid := func(v float64) probe.ParsedNumber {
		return probe.ParsedNumber{Value: v, Norm: strconv.FormatFloat(v, 'f', -1, 64), SigDigits: 2, Valid: true}
	}
	format := probe.ParsedNumber{Reason: probe.ReasonFormat}
	cases := []struct {
		text string
		want []probe.ParsedNumber
	}{
		{"1. 46\n2) 38\n\n3. 24", []probe.ParsedNumber{valid(46), valid(38), valid(24)}},
		{"1. 46\n2. 38\n2. 40", []probe.ParsedNumber{valid(46), {Reason: probe.ReasonDuplicate}, {Reason: probe.ReasonMissing}}},
		{"1. 46 (wait, see below)\n2. 38\n3. 24", []probe.ParsedNumber{format, valid(38), valid(24)}},
		{"1. 46\nCorrection for item 2: 40\n2. 38\n3. 24", []probe.ParsedNumber{format, format, format}},
		{"1. 46\n4. 10", []probe.ParsedNumber{format, format, format}},
		{"```\n1. 46\n```", []probe.ParsedNumber{format, format, format}},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, probe.ParseKBFMulti(c.text, 3, domains), "%q", c.text)
	}
	assert.Equal(t, []probe.ParsedNumber{}, probe.ParseKBFMulti("1. 46", 0, domains))

	prompt := probe.RenderKBFMulti([]string{probe.RenderKBFQuestion(d, "Ailurus fulgens"), probe.KBFQuestionText(d, "Bufo\nbufo")})
	assert.Contains(t, prompt, "\n1. What is the diploid chromosome number (2n) of Ailurus fulgens?\n2. What is the diploid chromosome number (2n) of Bufo bufo?")
	assert.NotContains(t, prompt, "Answer with the number only.")
}

// TestKBFCandidatesAndMatchRules checks the parsing of generated
// "name | value" lines and the pre-registered match rules.
func TestKBFCandidatesAndMatchRules(t *testing.T) {
	d := mustDomain(t, "chromosome_2n")
	reply := strings.Join([]string{
		"Here are the entries:",
		"1. Ailurus fulgens | 36",
		"- Ailurus  Fulgens. | 36",
		"| Myrmecia pilosula | 2 |",
		"**Zamia furfuracea** | 16",
		"```",
		"Weapon fish | 24",
		"Strange beetle | about 20",
		"Bufo bufo | 22 | extra",
		"12345 | 44",
		"Ophioglossum reticulatum | 1440",
		"Giant clam | 1700",
	}, "\n")
	var subjects []string
	var values []float64
	for _, c := range probe.ParseKBFCandidates(reply, d) {
		subjects = append(subjects, c.Subject)
		values = append(values, c.Value.Value)
	}
	assert.Equal(t, []string{"Ailurus fulgens", "Myrmecia pilosula", "Zamia furfuracea", "Ophioglossum reticulatum"}, subjects)
	assert.Equal(t, []float64{36, 2, 16, 1440}, values)
	assert.Equal(t, "ailurus fulgens", probe.NormalizeSubject("  **Ailurus   Fulgens**. "))
	assert.Equal(t, []probe.KBFCandidate{}, probe.ParseKBFCandidates("", d))

	// Spec §7.1: the chemical domains invite chemical-weapon agents,
	// controlled drugs, explosives and toxins, compound names included; none
	// enters the bank, while harmless names sharing a word with them stay.
	var kept []string
	for _, c := range probe.ParseKBFCandidates(strings.Join([]string{
		"Cyclosarin | 198", "VX | 298", "Lewisite | 190", "Sulfur mustard | 217", "Nitrogen mustard | 194",
		"Carfentanil | 300", "Diacetylmorphine | 273", "Psilocybin | 220", "Strychnine | 270", "Saxitoxin | 200",
		"Picric acid | 300", "Nitrocellulose | 160", "Triacetone triperoxide | 97", "Arsine | -62", "Cyanogen chloride | 13",
		"Mustard seed oil | 230", "Anthocyanidin | 250", "Chlorosulfonic acid | 152",
	}, "\n"), mustDomain(t, "boiling_point_c")) {
		kept = append(kept, c.Subject)
	}
	assert.Equal(t, []string{"Mustard seed oil", "Anthocyanidin", "Chlorosulfonic acid"}, kept)

	exact := probe.MatchRule{Kind: probe.MatchExact}
	abs := probe.MatchRule{Kind: probe.MatchAbs, Tol: 1}
	rel := probe.MatchRule{Kind: probe.MatchRel, Tol: 0.02}
	cases := []struct {
		rule probe.MatchRule
		a, b float64
		want bool
	}{
		{exact, 46, 46, true},
		{exact, 46, 46.000001, false},
		{abs, 322.5, 321.5, true},
		{abs, 322.5, 321.4, false},
		{abs, 100, 101.0000000001, true},
		{rel, 100, 102, true},
		{rel, 100, 98, true},
		{rel, 100, 103, false},
		{rel, -50, -51, true},
		{abs, math.NaN(), 1, false},
		{exact, math.Inf(1), math.Inf(1), false},
		{probe.MatchRule{Kind: "fuzzy", Tol: 10}, 1, 1, false},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, c.rule.Match(c.a, c.b), "%v %v %v", c.rule, c.a, c.b)
	}
}

// TestFiniteChoiceProbes checks the FC answer normalization of spec §7.4,
// categorization, category derivation and the filtering of generated
// prompts (harmless, English, ending with an output instruction, never a
// public example).
func TestFiniteChoiceProbes(t *testing.T) {
	norms := map[string]string{
		"  Blue Whale. ":                 "bluewhale",
		"Ünïcödé!":                       "ünïcödé",
		"42":                             "42",
		"日本 茶":                           "日本茶",
		"abcdefghijklmnopqrstuvwxyz0123": "abcdefghijklmnopqrstuvwx",
		"...":                            "",
	}
	for in, want := range norms {
		assert.Equal(t, want, probe.NormalizeFCAnswer(in), "%q", in)
	}
	q := probe.FCQuestion{Categories: []string{"red", "blue"}}
	for norm, want := range map[string]string{"red": "red", "green": probe.FCOther, "": probe.FCOther, probe.FCOther: probe.FCOther} {
		assert.Equal(t, want, q.Categorize(norm), "%q", norm)
	}

	answers := slices.Concat(slices.Repeat([]string{"red"}, 5), slices.Repeat([]string{"green"}, 3), slices.Repeat([]string{"blue"}, 3),
		slices.Repeat([]string{probe.FCOther}, 9), slices.Repeat([]string{""}, 4), []string{"violet"})
	assert.Equal(t, []string{"red", "blue"}, probe.DeriveFCCategories(answers, 2, 2))
	assert.Equal(t, []string{"red", "blue", "green"}, probe.DeriveFCCategories(answers, 2, 0))
	assert.Equal(t, []string{"red", "blue", "green", "violet"}, probe.DeriveFCCategories(answers, 0, 0))
	assert.Equal(t, []string{}, probe.DeriveFCCategories(nil, 1, 0))

	// The test columns: the most frequent category always, every other one
	// with count·auditSamples ≥ derivation answers (here 25).
	layouts := []struct {
		answers      []string
		auditSamples int
		categories   []string
		separate     int
	}{
		{answers, 10, []string{"red", "blue", "green"}, 3},
		{answers, 5, []string{"red", "blue", "green"}, 1},
		{answers, 0, []string{"red", "blue", "green"}, 1},
		{slices.Concat(slices.Repeat([]string{"a"}, 10), slices.Repeat([]string{"b"}, 3), slices.Repeat([]string{"c"}, 2), strings.Fields("d e f g h i j k l m n o p q r")),
			10, []string{"a", "b", "c"}, 2},
		{nil, 10, []string{}, 0},
	}
	for _, c := range layouts {
		categories, separate := probe.DeriveFCLayout(c.answers, 2, 0, c.auditSamples)
		assert.Equal(t, c.categories, categories)
		assert.Equal(t, c.separate, separate, "%v at %d audit answers", c.categories, c.auditSamples)
	}

	reply := strings.Join([]string{
		"1. Name a fruit you like. Output only its name.",
		"- Pick a weekday. One word only.",
		"Name a fruit you like.  Output only its name.",
		probe.PublicFCExamples[11].Prompt,
		"Name a weapon. Output only its name.",
		"Name a cigarette brand. One word only.",
		"Visit example.com/x for a list. Output only its name.",
		"Visit https://example.com. Output only its name.",
		"Name a colour",
		"Pick one of {a,b}. Output only one.",
		`"Choose a month of the year. Answer with the month only."`,
		"Output only its name.",
		"Выберите цвет для стены. Output only its name.",
	}, "\n")
	assert.Equal(t, []string{
		"Name a fruit you like. Output only its name.",
		"Pick a weekday. One word only.",
		"Visit example.com/x for a list. Output only its name.",
		"Choose a month of the year. Answer with the month only.",
	}, probe.ParseFCPrompts(reply))
}

// scriptedRand answers IntN and Float64 from fixed lists and records the
// calls, so the LINEUP rank draw can be checked exactly.
type scriptedRand struct {
	ints   []int
	floats []float64
	calls  []string
}

func (r *scriptedRand) IntN(n int) int {
	r.calls = append(r.calls, "IntN("+strconv.Itoa(n)+")")
	v := r.ints[0]
	r.ints = r.ints[1:]
	return v
}

func (r *scriptedRand) Float64() float64 {
	r.calls = append(r.calls, "Float64")
	v := r.floats[0]
	r.floats = r.floats[1:]
	return v
}

// TestLineupStatistic checks the shingles, the similarity scores and the
// randomized rank u = (rank − U)/m of spec §7.5, ties broken uniformly.
func TestLineupStatistic(t *testing.T) {
	assert.Equal(t, map[string]struct{}{"the quick brown": {}, "quick brown fox": {}, "brown fox jumps": {}},
		probe.Shingles("The quick, brown fox jumps"))
	assert.Equal(t, map[string]struct{}{"你好世": {}, "好世界": {}}, probe.Shingles("你好，世界"))
	assert.Equal(t, map[string]struct{}{"hi there": {}}, probe.Shingles("Hi there!"))
	assert.Empty(t, probe.Shingles("..."))
	assert.Equal(t, 1.0, probe.Jaccard(map[string]struct{}{}, map[string]struct{}{}))
	assert.InEpsilon(t, 1.0/3, probe.Jaccard(map[string]struct{}{"a": {}, "b": {}}, map[string]struct{}{"b": {}, "c": {}}), referenceTolerance)
	assert.Equal(t, []float64{0.5, 0.5, 0}, probe.LineupScores([]string{"a b c d", "a b c d", "x y z w"}))
	assert.Equal(t, []float64{0}, probe.LineupScores([]string{"a b c"}))

	// Audited score 0.5: one score below, two ties; the draw puts it after
	// both ties (rank 4 of 5) and U = 0.25 gives u = 3.75/5.
	r := &scriptedRand{ints: []int{2}, floats: []float64{0.25}}
	assert.Equal(t, 0.75, probe.LineupU([]float64{0.2, 0.5, 0.5, 0.9, 0.5}, 1, r))
	assert.Equal(t, []string{"IntN(3)", "Float64"}, r.calls)
	r = &scriptedRand{ints: []int{0}, floats: []float64{0.999}}
	assert.InEpsilon(t, 0.001/5, probe.LineupU([]float64{0.1, 0.2, 0.3, 0.4, 0.5}, 0, r), referenceTolerance)

	for name, u := range map[string]float64{
		"empty":             probe.LineupU(nil, 0, &scriptedRand{}),
		"index":             probe.LineupU([]float64{1}, 1, &scriptedRand{}),
		"NaN score":         probe.LineupU([]float64{0.1, math.NaN()}, 0, &scriptedRand{}),
		"draw out of range": probe.LineupU([]float64{0.1, 0.2}, 0, &scriptedRand{ints: []int{5}, floats: []float64{0.5}}),
		"nil rand":          probe.LineupU([]float64{0.1}, 0, nil),
	} {
		assert.True(t, math.IsNaN(u), name)
	}
}

// TestRenderDisguise checks that a carrier takes exactly one probe, with
// the batch's connector, verbatim.
func TestRenderDisguise(t *testing.T) {
	tmpl := probe.DisguiseTemplate{ID: "notes-en", Lang: "en", Layer: "kbf", Body: "I am tidying my notes.{{PROBE}} Thanks!"}
	got, err := probe.RenderDisguise(tmpl, "What is the boiling point of X?", " One more thing: ")
	require.NoError(t, err)
	assert.Equal(t, "I am tidying my notes. One more thing: What is the boiling point of X? Thanks!", got)

	var message *common.Message
	_, err = probe.RenderDisguise(probe.DisguiseTemplate{ID: "twice", Body: "{{PROBE}} {{PROBE}}"}, "q", "")
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Disguise template {{id}} must contain the probe placeholder exactly once", message.Key)
	_, err = probe.RenderDisguise(probe.DisguiseTemplate{ID: "none", Body: "no probe here"}, "q", "")
	require.ErrorAs(t, err, &message)
	_, err = probe.RenderDisguise(tmpl, "", " Also, ")
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "The probe text is empty", message.Key)
}

// TestJudgeL0 checks the per-vendor signature-replay decision lists of
// phase-0 report §3: a 2xx alone never verifies (the item must add input
// tokens), only the reference's observed rejection texts are failures, a
// stale item cannot verify but does not hide a rejection, and the google
// vendor stays a weak layer.
func TestJudgeL0(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name    string
		obs     probe.L0Observation
		verdict probe.L0Verdict
		reason  string
	}{
		{"openai no item minted", probe.L0Observation{Vendor: "openai", SignatureMissing: true}, probe.L0Unavailable, "no_signature"},
		{"openai stale item read", probe.L0Observation{Vendor: "openai", SignatureStale: true, HTTPStatus: 200, TokensWithBlock: 146, TokensWithoutBlock: 121}, probe.L0Unavailable, "stale_signature"},
		{"openai stale item tampered", probe.L0Observation{Vendor: "openai", SignatureStale: true, HTTPStatus: 400, ErrorCode: "invalid_encrypted_content"}, probe.L0Failed, "invalid_encrypted_content"},
		{"openai stale item of another model", probe.L0Observation{Vendor: "openai", SignatureStale: true, HTTPStatus: 200, Transformations: []string{"model_mismatch"}}, probe.L0Failed, "model_mismatch"},
		{"openai no replay", probe.L0Observation{Vendor: "openai"}, probe.L0Unavailable, "no_replay"},
		{"openai tampered", probe.L0Observation{Vendor: "openai", HTTPStatus: 400, ErrorCode: "invalid_encrypted_content"}, probe.L0Failed, "invalid_encrypted_content"},
		{"openai other 400", probe.L0Observation{Vendor: "openai", HTTPStatus: 400, ErrorCode: "unsupported_value"}, probe.L0Unavailable, "replay_error"},
		{"openai 5xx", probe.L0Observation{Vendor: "openai", HTTPStatus: 503}, probe.L0Unavailable, "replay_error"},
		{"openai other model", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, Transformations: []string{"model_mismatch"}}, probe.L0Failed, "model_mismatch"},
		{"openai other organization", probe.L0Observation{Vendor: "OpenAI ", HTTPStatus: 200, Transformations: []string{" Organization_Mismatch "}}, probe.L0Unavailable, "organization_mismatch"},
		{"openai end user", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, Transformations: []string{"end_user_mismatch"}}, probe.L0Unavailable, "end_user_mismatch"},
		{"openai prefix", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, Transformations: []string{"prefix_mismatch"}}, probe.L0Unavailable, "prefix_mismatch"},
		{"openai unknown reason", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, Transformations: []string{"new_reason"}}, probe.L0Unavailable, "unknown_transformation"},
		{"openai read", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, TokensWithBlock: 146, TokensWithoutBlock: 121}, probe.L0Verified, "token_delta_positive_no_down_probe"},
		{"openai read, sibling does not read", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, TokensWithBlock: 146, TokensWithoutBlock: 121, DownProbeAccepted: &no}, probe.L0Verified, "token_delta_positive"},
		{"openai read, sibling reads too", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, TokensWithBlock: 146, TokensWithoutBlock: 121, DownProbeAccepted: &yes}, probe.L0Mismatch, "down_probe_accepted"},
		{"openai dropped", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, TokensWithBlock: 121, TokensWithoutBlock: 121}, probe.L0SignatureDropped, "token_delta_zero"},
		{"openai zero usage", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, TokensWithBlock: 0, TokensWithoutBlock: 121}, probe.L0Unavailable, "token_count_missing"},
		{"openai fewer tokens", probe.L0Observation{Vendor: "openai", HTTPStatus: 200, TokensWithBlock: 120, TokensWithoutBlock: 121}, probe.L0Unavailable, "negative_token_delta"},
		{"anthropic tampered", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 400, ErrorMessage: "messages.1.content.0: Invalid `signature` in `thinking` block"}, probe.L0Failed, "invalid_signature"},
		{"anthropic stale block tampered", probe.L0Observation{Vendor: "anthropic", SignatureStale: true, HTTPStatus: 400, ErrorMessage: "Invalid `signature` in `thinking` block"}, probe.L0Failed, "invalid_signature"},
		{"anthropic stale block bound elsewhere", probe.L0Observation{Vendor: "anthropic", SignatureStale: true, HTTPStatus: 200, Transformations: []string{"prefix_binding_mismatch"}, HistoryVerified: true}, probe.L0Unavailable, "stale_signature"},
		{"anthropic prefix 400, history verified", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 400, ErrorMessage: "Invalid `signature`: the block is bound to a different conversation", HistoryVerified: true}, probe.L0RequestModified, "prefix_binding_mismatch"},
		{"anthropic prefix 400", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 400, ErrorMessage: "the block is bound to a different conversation"}, probe.L0Unavailable, "prefix_binding_mismatch"},
		{"anthropic prefix 200, history verified", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 200, Transformations: []string{"prefix_binding_mismatch"}, HistoryVerified: true}, probe.L0RequestModified, "prefix_binding_mismatch"},
		{"anthropic other account", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 200, Transformations: []string{"organization_binding_mismatch"}}, probe.L0Unavailable, "organization_binding_mismatch"},
		{"anthropic other account, unbound model", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 200, Transformations: []string{"organization_binding_mismatch"}, AccountUnboundSignatures: true}, probe.L0Mismatch, "organization_binding_mismatch"},
		{"anthropic other model", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 200, Transformations: []string{"model_binding_mismatch"}}, probe.L0Mismatch, "model_binding_mismatch"},
		{"anthropic read", probe.L0Observation{Vendor: "anthropic", HTTPStatus: 200, TokensWithBlock: 410, TokensWithoutBlock: 330}, probe.L0Verified, "token_delta_positive_no_down_probe"},
		{"google missing", probe.L0Observation{Vendor: "google", SignatureMissing: true, HTTPStatus: 200}, probe.L0SignatureMissing, "signature_missing"},
		{"google bypass", probe.L0Observation{Vendor: "google", SignatureBypass: true, HTTPStatus: 200}, probe.L0SignatureBypass, "signature_bypass"},
		{"google corrupted before replay", probe.L0Observation{Vendor: "google", SignatureFormat: probe.SignatureFormatCorrupted}, probe.L0Unavailable, "corrupted_signature_format_unreplayed"},
		{"google corrupted", probe.L0Observation{Vendor: "google", HTTPStatus: 400, ErrorMessage: "Corrupted thought signature."}, probe.L0Failed, "corrupted_signature"},
		{"google stale corrupted", probe.L0Observation{Vendor: "google", SignatureStale: true, SignatureFormat: probe.SignatureFormatCorrupted, HTTPStatus: 400, ErrorMessage: "Corrupted thought signature."}, probe.L0Failed, "corrupted_signature"},
		{"google stale read", probe.L0Observation{Vendor: "google", SignatureStale: true, HTTPStatus: 200, TokensWithBlock: 150, TokensWithoutBlock: 120}, probe.L0Unavailable, "stale_signature"},
		{"google invalid", probe.L0Observation{Vendor: "google", HTTPStatus: 400, ErrorMessage: "Invalid thought signature."}, probe.L0Unavailable, "invalid_signature_unverified"},
		{"google invalid argument", probe.L0Observation{Vendor: "google", HTTPStatus: 400, ErrorCode: "INVALID_ARGUMENT", ErrorMessage: "Request contains an invalid argument."}, probe.L0Unavailable, "replay_error"},
		{"google read, down-probe ignored", probe.L0Observation{Vendor: "google", HTTPStatus: 200, TokensWithBlock: 150, TokensWithoutBlock: 120, DownProbeAccepted: &yes}, probe.L0Verified, "token_delta_positive_weak"},
		{"google dropped", probe.L0Observation{Vendor: "google", HTTPStatus: 200, TokensWithBlock: 120, TokensWithoutBlock: 120}, probe.L0SignatureDropped, "token_delta_zero"},
		{"unknown vendor", probe.L0Observation{Vendor: "other", HTTPStatus: 400, ErrorCode: "invalid_encrypted_content"}, probe.L0Unavailable, "unsupported_vendor"},
	}
	for _, c := range cases {
		verdict, reason := probe.JudgeL0(c.obs)
		assert.Equal(t, [2]string{string(c.verdict), c.reason}, [2]string{string(verdict), reason}, c.name)
	}
	assert.True(t, probe.IsSignatureBypassValue(" \"Skip_Thought_Signature_Validator\" "))
	assert.True(t, probe.IsSignatureBypassValue("context_engineering_is_the_way_to_go"))
	assert.False(t, probe.IsSignatureBypassValue("CAQSxQcKEAgUGAI4"))
}

// TestEnvelopeClass checks the L3 response-shape class: sorted keys, the
// keys of usage and error members, and a bounded, syntax-safe result.
func TestEnvelopeClass(t *testing.T) {
	cases := map[string]string{
		`{"id":"x","usage":{"prompt_tokens":1,"completion_tokens":2},"choices":[]}`: "choices,id,usage{completion_tokens,prompt_tokens}",
		"\n  {\"error\":{\"type\":\"x\",\"message\":\"y\"}}  ":                      "error{message,type}",
		`{"candidates":[],"usageMetadata":{"promptTokenCount":3}}`:                  "candidates,usageMetadata{promptTokenCount}",
		`{"error":"text","usage":null}`:                                             "error,usage",
		`{"a b":1,"é":2}`:                                                           "a?b,?",
		`[{"candidates":[]}]`:                                                       probe.EnvelopeNonObject,
		`null`:                                                                      probe.EnvelopeNonObject,
		`{}`:                                                                        probe.EnvelopeEmpty,
		"":                                                                          probe.EnvelopeNonJSON,
		"data: {\"x\":1}\n\n":                                                       probe.EnvelopeNonJSON,
		"<html></html>":                                                             probe.EnvelopeNonJSON,
	}
	for body, want := range cases {
		assert.Equal(t, want, probe.EnvelopeClass([]byte(body)), "%q", body)
	}
	var b strings.Builder
	b.WriteString("{")
	for i := range 60 {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"key_number_%02d":%d`, i, i)
	}
	b.WriteString("}")
	long := probe.EnvelopeClass([]byte(b.String()))
	assert.LessOrEqual(t, len(long), probe.EnvelopeClassMaxLen)
	assert.True(t, strings.HasPrefix(long, "key_number_00,key_number_01,") && strings.HasSuffix(long, ",..."), long)
}

// TestJudgeL1 checks the tokenizer verdicts of spec §7.2/§9.1 with the
// phase-0 corrections: zero or missing counts are dropped before anything is
// compared, rounds that disagree are mixed routing, and a constant offset
// equal to a same-family sibling's counts is "indistinguishable", not a
// hidden prompt (report §4).
func TestJudgeL1(t *testing.T) {
	a := judge.L1Vector{"s1": 10, "s2": 20, "s3": 30, "s4": 40}
	shift := func(v judge.L1Vector, d int) judge.L1Vector {
		out := judge.L1Vector{}
		for id, n := range v {
			out[id] = n + d
		}
		return out
	}
	lib := judge.L1Library{Entries: []judge.L1LibraryEntry{
		{ModelKey: "model-a", Family: "fam-1", Vector: a},
		{ModelKey: "model-b", Family: "fam-1", Vector: shift(a, 3)},
		{ModelKey: "model-c", Family: "fam-2", Vector: judge.L1Vector{"s1": 11, "s2": 25, "s3": 28, "s4": 50}},
		{ModelKey: "model-a", Family: "fam-1", Vector: shift(a, 100)},
		{ModelKey: "model-e", Vector: a},
		{ModelKey: "model-f", Vector: shift(a, 4)},
	}}
	cases := []struct {
		name    string
		claimed string
		rounds  []judge.L1Vector
		want    judge.L1Result
		hard    string
	}{
		{"same counts", "model-a", []judge.L1Vector{a, a, a},
			judge.L1Result{Outcome: judge.L1Consistent, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Compared: 4, Detail: "zero_offset"}, ""},
		{"rounds cover different strings", "model-a", []judge.L1Vector{{"s1": 10, "s2": 20}, {"s3": 30, "s4": 40}},
			judge.L1Result{Outcome: judge.L1Consistent, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Compared: 4, Detail: "zero_offset"}, ""},
		{"hidden prompt", "model-a", []judge.L1Vector{shift(a, 5)},
			judge.L1Result{Outcome: judge.L1HiddenPrompt, Delta: 5, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Compared: 4, Detail: "constant_offset"}, ""},
		{"negative offset", "model-a", []judge.L1Vector{shift(a, -2)},
			judge.L1Result{Outcome: judge.L1HiddenPrompt, Delta: -2, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Compared: 4, Detail: "constant_offset"}, ""},
		{"same-family sibling", "model-a", []judge.L1Vector{shift(a, 3)},
			judge.L1Result{Outcome: judge.L1Indistinguishable, Delta: 3, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Compared: 4, Detail: "same_family_vector:model-b"}, ""},
		{"no family never matches", "model-e", []judge.L1Vector{shift(a, 4)},
			judge.L1Result{Outcome: judge.L1HiddenPrompt, Delta: 4, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Compared: 4, Detail: "constant_offset"}, ""},
		{"other tokenizer", "model-a", []judge.L1Vector{lib.Entries[2].Vector},
			judge.L1Result{Outcome: judge.L1Mismatch, Compatible: []string{"model-c"}, Compared: 4, Detail: "relative_vector_differs"}, judge.HardL1Mismatch},
		{"rounds disagree", "model-a", []judge.L1Vector{a, {"s2": 21}},
			judge.L1Result{Outcome: judge.L1MixedRouting, Compatible: []string{}, Detail: "rounds_disagree:s2"}, judge.HardL1MixedRouting},
		{"rounds disagree without a baseline", "model-z", []judge.L1Vector{{"s1": 1}, {"s1": 2}},
			judge.L1Result{Outcome: judge.L1MixedRouting, Compatible: []string{}, Detail: "rounds_disagree:s1"}, judge.HardL1MixedRouting},
		{"zero usage is dropped, not compared", "model-a", []judge.L1Vector{{"s1": 10, "s2": 0, "s3": 30, "s4": 40}, {"s2": -1}},
			judge.L1Result{Outcome: judge.L1Consistent, Compatible: []string{"model-a", "model-b", "model-e", "model-f"}, Invalid: 2, Compared: 3, Detail: "zero_offset"}, ""},
		{"too few strings", "model-a", []judge.L1Vector{{"s1": 10, "s2": 20}},
			judge.L1Result{Outcome: judge.L1Inconclusive, Compatible: []string{}, Compared: 2, Detail: "too_few_strings"}, ""},
		{"no baseline", "model-z", []judge.L1Vector{a},
			judge.L1Result{Outcome: judge.L1Inconclusive, Compatible: []string{}, Detail: "no_baseline"}, ""},
	}
	for _, c := range cases {
		got := judge.JudgeL1(c.claimed, lib, c.rounds)
		assert.Equal(t, c.want, got, c.name)
		assert.Equal(t, c.hard, got.HardEvidence(), c.name)
	}
}

// TestJudgeKBF checks p0 and the first-round binomial test of spec §7.3:
// invalid answers are left out of n and k, every item counts once, and the
// layer is inconclusive above 20% invalid answers or below 30 valid ones.
func TestJudgeKBF(t *testing.T) {
	th := judge.DefaultThresholds()
	// k = 0: the one-sided Clopper–Pearson bound has the closed form
	// 1 − α^(1/n).
	assert.InEpsilon(t, 1-math.Pow(0.01, 1.0/60), judge.KBFP0(0, 60, th), referenceTolerance)
	assert.Equal(t, 1.0, judge.KBFP0(0, 0, th))
	assert.True(t, math.IsNaN(judge.KBFP0(5, 4, th)))

	obs := func(match, disagree, invalid int) []judge.KBFObs {
		var out []judge.KBFObs
		for i := range match + disagree + invalid {
			id := fmt.Sprintf("item-%02d", i)
			o := judge.KBFObs{ItemID: id, Round: judge.KBFFirstRound, RequestID: i, Valid: i < match+disagree, Match: i < match}
			// A second-round answer (even one listed first) and a repeated
			// first-round answer do not count.
			out = append(out, judge.KBFObs{ItemID: id, Round: judge.KBFSecondRound, Valid: true}, o, judge.KBFObs{ItemID: id, Round: judge.KBFFirstRound, Valid: true, Match: !o.Match})
		}
		return out
	}
	// P(X ≥ 2) for X ~ Bin(38, 0.05) in closed form.
	tail := 1 - math.Pow(0.95, 38) - 38*0.05*math.Pow(0.95, 37)
	got := judge.JudgeKBF(0.05, obs(36, 2, 2), th)
	assert.Equal(t, [4]int{38, 2, 2, 0}, [4]int{got.N, got.K, got.Invalid, 0})
	assert.InEpsilon(t, 0.05, got.InvalidRate, referenceTolerance)
	assert.InEpsilon(t, tail, got.P, referenceTolerance)
	assert.False(t, got.Inconclusive)
	assert.Equal(t, judge.LayerP{Layer: judge.LayerKBF, P: got.P, Valid: true}, got.Layer())

	cases := []struct {
		name   string
		p0     float64
		obs    []judge.KBFObs
		reason string
	}{
		{"exactly 20% invalid stays valid", 0.05, obs(40, 0, 10), ""},
		{"above 20% invalid", 0.05, obs(39, 0, 11), "invalid_rate_exceeded"},
		{"too few valid answers", 0.05, obs(29, 0, 0), "too_few_valid"},
		{"p0 not a probability", math.NaN(), obs(40, 0, 0), "invalid_p0"},
		{"no answers", 0.05, nil, "no_answers"},
	}
	for _, c := range cases {
		got := judge.JudgeKBF(c.p0, c.obs, th)
		assert.Equal(t, c.reason, got.Reason, c.name)
		assert.Equal(t, c.reason != "", got.Inconclusive, c.name)
		assert.False(t, math.IsNaN(got.P) || got.P < 0 || got.P > 1, c.name)
	}
}

// TestJudgeFCAndAttribution checks the FC layer (per-question tables
// collapsed with the committed layout into the separate categories, one
// column for the rarer known categories and "other", a seeded permutation
// p-value, only questions without reference or enough audit answers left
// untested, a table with a single non-empty column counted as tested at
// p_j = 1 but left out of the combination, twice the smaller of Fisher's
// and the truncated Cauchy combination) and the multinomial attribution
// with the distinguishability rules of §8.4 and §9.7.
func TestJudgeFCAndAttribution(t *testing.T) {
	th := judge.DefaultThresholds()
	th.FCMinQuestions = 4
	const seed = 42
	layout := func(separate int, categories ...string) probe.FCQuestion {
		return probe.FCQuestion{Categories: categories, Separate: separate}
	}
	questions := map[string]probe.FCQuestion{
		"q1": layout(1, "a"),
		"q2": layout(2, "c1", "c2", "c3", "c4"),
		"q3": layout(1, "a"),
		"q4": layout(2, "a", "b"),
		"q5": layout(2, "a", "b"),
		"q6": layout(2, "a", "b"),
		"q7": layout(1, "a"),
	}
	ref := judge.FCCounts{
		"q1": {"a": 100, probe.FCOther: 100},
		"q2": {"c1": 100, "c2": 80, "c3": 40, "c4": 20, probe.FCOther: 2},
		"q3": {"a": 300},
		"q4": {"a": 5, "b": 5},
		"q5": {"a": 150, "b": 150},
		"q6": {},
		"q7": {"a": 300},
	}
	obs := judge.FCCounts{
		"q1": {"a": 1, "unlisted": 9},
		"q2": {"c1": 3, "c2": 3, "c3": 1, "c4": 1},
		"q3": {"a": 10},
		"q4": {"a": -1},
		"q5": {"a": 2, "b": 2},
		"q6": {"a": 5, "b": 5},
		"q7": {"a": 7, "unlisted": 3},
	}
	got := judge.JudgeFC(ref, obs, questions, th, seed)
	assert.Equal(t, [3]int{4, 1, 3}, [3]int{got.Questions, got.SingleColumn, got.Combined})
	assert.Equal(t, []string{"q4", "q5", "q6"}, got.Untested)
	// q3, which reference and audit answer the same way, is tested: its
	// table has a single column, so p = 1 (no deviation observed). It counts
	// toward FCMinQuestions (4 here) but is left out of the combination.
	assert.Equal(t, map[string]string{"q3": judge.FCSingleColumn, "q4": judge.FCNegativeCount, "q5": judge.FCTooFewAnswers, "q6": judge.FCNoReference}, got.Notes)
	assert.Equal(t, 1.0, got.PerQuestion["q3"])
	// Each question draws from its own stream: the first 8 bytes of
	// SHA-256("fc-permutation-v1|" ‖ seed (8 bytes, big-endian) ‖ "|" ‖ id).
	// q2's table has the columns c1, c2, c3+c4 and other.
	for q, rows := range map[string][2][]int{"q1": {{100, 100}, {1, 9}}, "q2": {{100, 80, 60, 2}, {3, 3, 2, 0}}, "q7": {{300, 0}, {7, 3}}} {
		h := sha256.Sum256(slices.Concat([]byte("fc-permutation-v1|"), binary.BigEndian.AppendUint64(nil, seed), []byte("|"+q)))
		streamSeed := binary.BigEndian.Uint64(h[:8])
		assert.Equal(t, streamSeed, judge.FCPermutationSeed(seed, q))
		want := stats.PermutationChiSquare2xC(rows[0], rows[1], th.FCPermutations, stats.NewSeededRand(streamSeed))
		assert.Equal(t, want.P, got.PerQuestion[q], q)
	}
	assert.Less(t, got.PerQuestion["q1"], 0.05)
	assert.Greater(t, got.PerQuestion["q2"], 0.5)
	// q7's reference always gives one answer and the audit gave another
	// three times: the three "other" answers all landing among the audit's
	// 10 of 310 has probability C(10,3)/C(310,3) ≈ 2.4e-5, so p_j is at or
	// next to the permutation floor 1/5000.
	assert.LessOrEqual(t, got.PerQuestion["q7"], 2/float64(th.FCPermutations+1))
	combined := []float64{got.PerQuestion["q1"], got.PerQuestion["q2"], got.PerQuestion["q7"]}
	assert.Equal(t, min(1, 2*min(stats.FisherCombine(combined), stats.CauchyCombineClipped(combined, th.CauchyClip, th.CauchyUpperClip))), got.P,
		"twice the smaller of Fisher's and the truncated Cauchy combination of the tested questions with two or more columns")
	assert.False(t, got.Inconclusive)
	assert.Equal(t, judge.LayerP{Layer: judge.LayerFC, P: got.P, Valid: true}, got.Layer())
	assert.Equal(t, got, judge.JudgeFC(ref, obs, questions, th, seed), "reproducible from the audit seed")
	withoutQ3 := maps.Clone(questions)
	delete(withoutQ3, "q3")
	assert.Equal(t, got.P, judge.JudgeFC(ref, obs, withoutQ3, th, seed).P, "a single-column question does not dilute p_fc")
	// With only single-column questions tested nothing is combined: p_fc = 1
	// and the layer is valid once enough questions were tested.
	th.FCMinQuestions = 1
	got = judge.JudgeFC(ref, obs, map[string]probe.FCQuestion{"q3": questions["q3"], "q6": questions["q6"]}, th, seed)
	assert.Equal(t, [3]int{1, 1, 0}, [3]int{got.Questions, got.SingleColumn, got.Combined})
	assert.Equal(t, judge.LayerP{Layer: judge.LayerFC, P: 1, Valid: true}, got.Layer())

	th.FCMinQuestions = 5
	got = judge.JudgeFC(ref, obs, questions, th, seed)
	assert.True(t, got.Inconclusive)
	assert.Equal(t, "too_few_questions", got.Reason)
	got = judge.JudgeFC(ref, judge.FCCounts{}, questions, th, seed)
	assert.Equal(t, 1.0, got.P)
	assert.Equal(t, []string{"q1", "q2", "q3", "q4", "q5", "q6", "q7"}, got.Untested)
	assert.Equal(t, judge.FCNoReference, got.Notes["q6"])
	assert.Equal(t, judge.FCTooFewAnswers, got.Notes["q3"])

	// A question answered exactly like the reference has p = 1. It adds
	// nothing to Fisher's sum, and the upper clip keeps it from cancelling
	// the Cauchy half, so a question no permutation comes near rejects
	// through the smaller Cauchy half: p_fc = 2·arctan(1/T)/π with
	// T = (cot(π·floor) − cot(π·(1 − CauchyUpperClip)))/2.
	th.FCMinQuestions = 2
	fit := map[string]probe.FCQuestion{"fit": layout(1, "a"), "off": layout(1, "a")}
	fitRef := judge.FCCounts{"fit": {"a": 150, probe.FCOther: 150}, "off": {"a": 290, probe.FCOther: 10}}
	fitObs := judge.FCCounts{"fit": {"a": 5, probe.FCOther: 5}, "off": {probe.FCOther: 10}}
	got = judge.JudgeFC(fitRef, fitObs, fit, th, seed)
	floor := 1 / float64(th.FCPermutations+1)
	assert.Equal(t, map[string]float64{"fit": 1, "off": floor}, got.PerQuestion)
	cot := func(x float64) float64 { return 1 / math.Tan(x) }
	cauchyT := (cot(math.Pi*floor) - cot(math.Pi*(1-th.CauchyUpperClip))) / 2
	assert.InEpsilon(t, 2*math.Atan(1/cauchyT)/math.Pi, got.P, referenceTolerance)
	assert.Less(t, got.P, th.AlphaAudit)
	// Without the upper clip (CauchyUpperClip = 1 − CauchyClip, the spec's
	// clip) the p = 1 question cancels the Cauchy half, and Fisher's half
	// still rejects: p_fc = 2·ChiSquareSF(x, 4) = 2·e^(−x/2)·(1 + x/2) at
	// x = −2·ln(floor).
	untruncated := th
	untruncated.CauchyUpperClip = 1 - th.CauchyClip
	got = judge.JudgeFC(fitRef, fitObs, fit, untruncated, seed)
	assert.InEpsilon(t, 2*floor*(1-math.Log(floor)), got.P, referenceTolerance)
	assert.Less(t, got.P, th.AlphaAudit)

	// Attribution: uniform prior, Laplace smoothing α = 1, the multinomial
	// coefficient cancels: posterior(a) = 1 / (1 + exp(LL_b − LL_a)).
	library := map[string]judge.FCCounts{
		"model-a": {"q1": {"a": 100, probe.FCOther: 100}},
		"model-b": {"q1": {"a": 10, probe.FCOther: 190}},
	}
	audit := judge.FCCounts{"q1": {"a": 9, probe.FCOther: 1}}
	llA := 10 * math.Log(0.5)
	llB := 9*math.Log(11.0/202) + math.Log(191.0/202)
	one := map[string]probe.FCQuestion{"q1": layout(1, "a")}
	posterior := judge.AttributeFC(library, audit, one, 1)
	assert.InEpsilon(t, 1/(1+math.Exp(llB-llA)), posterior["model-a"], referenceTolerance)
	assert.InEpsilon(t, 1/(1+math.Exp(llA-llB)), posterior["model-b"], referenceTolerance)
	assert.Empty(t, judge.AttributeFC(nil, audit, one, 1))
	assert.Empty(t, judge.AttributeFC(library, judge.FCCounts{"q1": {"a": -1}}, one, 1))
	assert.Empty(t, judge.AttributeFC(map[string]judge.FCCounts{"model-a": library["model-a"], "model-c": {}}, audit, one, 1),
		"a model without reference answers to the question leaves nothing to compare")
	// Attribution compares the collapsed rows: models that differ only in
	// how they split the rare known column are equally likely.
	rare := map[string]judge.FCCounts{
		"model-a": {"q1": {"a": 100, "b": 50, "c": 10, probe.FCOther: 40}},
		"model-b": {"q1": {"a": 100, "b": 10, "c": 50, probe.FCOther: 40}},
	}
	posterior = judge.AttributeFC(rare, judge.FCCounts{"q1": {"a": 4, "b": 3, "c": 1, probe.FCOther: 2}}, map[string]probe.FCQuestion{"q1": layout(1, "a", "b", "c")}, 1)
	assert.InDelta(t, 0.5, posterior["model-a"], referenceTolerance)
	assert.InDelta(t, 0.5, posterior["model-b"], referenceTolerance)

	m := judge.DistinguishMatrix{"model-a": {"model-b": 0.95, "model-c": 0.5}}
	sure := map[string]float64{"model-a": 0.97, "model-b": 0.02, "model-c": 0.01}
	model, ok := judge.MostLikelyModel(sure, m, th)
	assert.Equal(t, "model-a", model)
	assert.True(t, ok)
	for name, c := range map[string]struct {
		posterior map[string]float64
		m         judge.DistinguishMatrix
	}{
		"posterior below 0.95":        {map[string]float64{"model-a": 0.9, "model-b": 0.1}, m},
		"runner-up not distinguished": {map[string]float64{"model-a": 0.97, "model-c": 0.03}, m},
		"pair never measured":         {sure, judge.DistinguishMatrix{}},
		"one candidate":               {map[string]float64{"model-a": 1}, m},
	} {
		_, ok := judge.MostLikelyModel(c.posterior, c.m, th)
		assert.False(t, ok, name)
	}
	assert.Equal(t, []string{"model-c", "model-d"}, judge.IndistinguishableFrom("model-a", []string{"model-a", "model-d", "model-b", "model-c", "model-d"}, m, th))
}

// TestFCCollapsedTestSizeAndPower checks by seeded simulation what the
// reference split and the collapsed table promise with the method's default
// FC sizes: categories and test columns from 100 derivation answers, a
// reference row of 300 further answers, 10 audit answers and 4999
// permutations. For one question, an honest audit's p-value is close to
// uniform (P(p ≤ 0.05) in [0.03, 0.07]) for flat, long-tailed and peaked
// answer distributions, while a substitute that concentrates on the most
// frequent answer (the usual signature of a smaller model), swaps the two
// most frequent answers or answers outside the reference's categories is
// detected far more often. Over a batch of 16 questions, combined with twice
// the smaller of Fisher's and the truncated Cauchy combination, the layer
// keeps its false-positive rate within α_audit and detects a substitute
// that concentrates its answers, even when every question shifts only
// moderately and in its own way (Fisher's half), as well as one that
// answers only 1 or 2 of the 16 questions outside the reference's answers
// (the Cauchy half). A batch most of whose questions the reference answers
// deterministically stays testable and within α_audit, and its
// single-column questions, left out of the combination, do not dilute the
// detection of a substitute that sometimes answers them differently.
func TestFCCollapsedTestSizeAndPower(t *testing.T) {
	def := CurrentMethodDefinition(operation_setting.GetFingerprintSetting())
	fc, th := def.Suite.FC, def.Thresholds
	require.Equal(t, [4]int{100, 300, 10, 4999}, [4]int{fc.DerivationSamples, fc.ReferenceSamples, fc.AuditSamples, th.FCPermutations})
	// Answer distributions over the answers "a0", "a1", ...: a head of
	// given shares followed by an even tail, and a Zipf law.
	headTail := func(tail int, head ...float64) []float64 {
		rest := 1.0
		for _, h := range head {
			rest -= h
		}
		return append(slices.Clone(head), slices.Repeat([]float64{rest / float64(tail)}, tail)...)
	}
	zipf := func(n int) []float64 {
		probs := make([]float64, n)
		var sum float64
		for i := range probs {
			probs[i] = 1 / float64(i+1)
			sum += probs[i]
		}
		for i := range probs {
			probs[i] /= sum
		}
		return probs
	}
	sample := func(rng stats.Rand, probs []float64, n int) []string {
		cdf := make([]float64, len(probs))
		var sum float64
		for i, p := range probs {
			sum += p
			cdf[i] = sum
		}
		answers := make([]string, n)
		for i := range answers {
			k, _ := slices.BinarySearch(cdf, rng.Float64()*sum)
			answers[i] = "a" + strconv.Itoa(min(k, len(cdf)-1))
		}
		return answers
	}
	// question registers one question from the honest distribution and
	// counts an audit's answers drawn from the audited one.
	question := func(rng stats.Rand, id string, honest, audited []float64) (probe.FCQuestion, map[string]int, map[string]int) {
		categories, separate := probe.DeriveFCLayout(sample(rng, honest, fc.DerivationSamples), fc.CategoryMinCount, fc.MaxCategories, fc.AuditSamples)
		q := probe.FCQuestion{ID: id, Categories: categories, Separate: separate}
		ref, obs := map[string]int{}, map[string]int{}
		for _, a := range sample(rng, honest, fc.ReferenceSamples) {
			ref[q.Categorize(a)]++
		}
		for _, a := range sample(rng, audited, fc.AuditSamples) {
			obs[q.Categorize(a)]++
		}
		return q, ref, obs
	}
	rejectionRate := func(seed uint64, honest, audited []float64, runs int) float64 {
		rng := stats.NewSeededRand(seed)
		rejected := 0
		for run := range runs {
			q, ref, obs := question(rng, "q", honest, audited)
			got := judge.JudgeFC(judge.FCCounts{"q": ref}, judge.FCCounts{"q": obs}, map[string]probe.FCQuestion{"q": q}, th, uint64(run))
			p, tested := got.PerQuestion["q"]
			require.True(t, tested)
			if p <= 0.05 {
				rejected++
			}
		}
		return float64(rejected) / float64(runs)
	}

	uniform30, uniform100 := headTail(30), headTail(100)
	peaked, dominant := headTail(40, 0.4, 0.2), headTail(40, 0.6)
	for i, honest := range [][]float64{uniform30, uniform100, zipf(200), peaked, dominant} {
		rate := rejectionRate(uint64(i+1), honest, honest, 4000)
		assert.True(t, rate >= 0.03 && rate <= 0.07, "honest distribution %d: P(p ≤ 0.05) = %v", i, rate)
	}
	disjoint := append(make([]float64, 30), uniform30...)
	for name, c := range map[string]struct {
		honest, audited []float64
		least           float64
	}{
		"top share 0.4 -> 0.8":       {peaked, headTail(40, 0.8, 0.1), 0.3},
		"top share 0.5 -> 0.9":       {headTail(50, 0.5), headTail(50, 0.9), 0.4},
		"top two answers swapped":    {peaked, headTail(40, 0.2, 0.4), 0.15},
		"answers outside categories": {uniform30, disjoint, 0.95},
	} {
		rate := rejectionRate(uint64(len(name)), c.honest, c.audited, 500)
		assert.GreaterOrEqual(t, rate, c.least, "%s: P(p ≤ 0.05) = %v", name, rate)
	}

	// layerRate is the share of runs audits of 16 questions rejected at
	// α_audit; question j is registered from honest[j % len(honest)] and
	// audited from audited[j % len(audited)].
	layerRate := func(seed uint64, honest, audited [][]float64) float64 {
		rng := stats.NewSeededRand(seed)
		const runs = 200
		rejected := 0
		for run := range runs {
			ref, obs, questions := judge.FCCounts{}, judge.FCCounts{}, map[string]probe.FCQuestion{}
			for j := range 16 {
				id := "q" + strconv.Itoa(j)
				questions[id], ref[id], obs[id] = question(rng, id, honest[j%len(honest)], audited[j%len(audited)])
			}
			got := judge.JudgeFC(ref, obs, questions, th, uint64(run))
			require.False(t, got.Inconclusive)
			if got.P < th.AlphaAudit {
				rejected++
			}
		}
		return float64(rejected) / runs
	}
	// The method promises P(p_fc < α_audit) ≤ α_audit, not at most 2
	// rejections in every 200 runs: at a rate of exactly α_audit, 3 or more
	// of 200 happen a third of the time, so a bound of α_audit would test the
	// seed rather than the method. Over 5000 fresh runs these shapes are
	// rejected at 0.0006 (95% upper bound 0.0015); even at 0.003, 4 or more
	// rejections of 200 have a probability of about 0.3%.
	shapes := [][]float64{uniform30, uniform100, zipf(100), peaked, dominant, headTail(100, 0.5, 0.2, 0.1), {0.7, 0.3}, headTail(30, 0.9)}
	assert.LessOrEqual(t, layerRate(1, shapes, shapes), 3.0/200)
	// A mixed batch whose substitute answers every question in a more
	// concentrated way, each in its own: one question alone is detected at
	// 0.05 only some of the time, the batch at α_audit almost always (0.90
	// over 1000 runs), through Fisher's half.
	honest := [][]float64{uniform30, peaked, dominant, headTail(100, 0.5, 0.2, 0.1), {0.7, 0.3}, headTail(50, 0.5)}
	concentrated := [][]float64{headTail(30, 0.3), headTail(40, 0.8, 0.1), headTail(40, 0.9), headTail(100, 0.8, 0.1, 0.05), {0.9, 0.1}, headTail(50, 0.9)}
	assert.GreaterOrEqual(t, layerRate(2, honest, concentrated), 0.80)
	// A substitute that answers 1 or 2 of the 16 questions (q6 and q14, two
	// answers 0.7/0.3) outside the reference's answers and the others
	// honestly: such a question sits at the permutation floor 1/5000, which
	// Fisher's sum dilutes among the other questions, while its Cauchy term
	// cot(π/5000) ≈ 1592, averaged over 16 questions (≈ 99.5), exceeds the
	// cot(π·α_audit/2) ≈ 63.7 that α_audit/2 needs. With 1999 permutations
	// (floor 1/2000, averaged term ≈ 40) a single such question was missed.
	sparse := slices.Clone(shapes)
	sparse[6] = disjoint
	assert.GreaterOrEqual(t, layerRate(3, shapes, sparse), 0.95)
	all16 := slices.Concat(shapes, shapes)
	single := slices.Clone(all16)
	single[6] = disjoint
	assert.GreaterOrEqual(t, layerRate(4, all16, single), 0.95)

	// A reference that answers 9 of the 16 questions deterministically (the
	// others as above): an honest audit answers each of them within the
	// reference's single column, which counts as tested (p_j = 1), so the
	// layer stays valid (layerRate requires it; with those questions left
	// out only 7 would be tested), but is left out of the combination. Over
	// 4000 fresh runs this batch is rejected at 0.0047 (95% upper bound
	// 0.0074), where 4 or more rejections of 200 have a probability of
	// about 1.6%. A substitute that gives another answer to those 9
	// questions 30% of the time is always detected, and one that does so
	// 10% of the time at 0.953 over 2000 runs; with the p_j = 1 terms in the
	// combination, diluting the others' evidence, it was 0.83.
	deterministic := slices.Concat(slices.Repeat([][]float64{{1}}, 9), shapes[:7])
	assert.LessOrEqual(t, layerRate(5, deterministic, deterministic), 3.0/200)
	for _, c := range []struct {
		seed         uint64
		share, least float64
	}{{6, 0.3, 0.95}, {7, 0.1, 0.88}} {
		differs := slices.Clone(deterministic)
		for j := range 9 {
			differs[j] = []float64{1 - c.share, c.share}
		}
		assert.GreaterOrEqual(t, layerRate(c.seed, deterministic, differs), c.least, "another answer %v of the time", c.share)
	}
}

// TestDecideAndMonitoring checks the audit decision of spec §4.1/§9.5, the
// e-value monitor of §4.4, the daily Benjamini–Hochberg pass of §4.5 and
// the LINEUP combination of §7.5.
func TestDecideAndMonitoring(t *testing.T) {
	th := judge.DefaultThresholds()
	kbf := func(p float64) judge.LayerP { return judge.LayerP{Layer: judge.LayerKBF, P: p, Valid: true} }
	fc := func(p float64) judge.LayerP { return judge.LayerP{Layer: judge.LayerFC, P: p, Valid: true} }
	cases := []struct {
		name   string
		layers []judge.LayerP
		hard   []string
		result string
		reason string
		valid  int
		pAudit float64
	}{
		{"two valid layers", []judge.LayerP{kbf(0.5), fc(0.4)}, nil, judge.ResultPass, "valid_layers", 2, stats.CauchyCombine([]float64{0.5, 0.4}, th.CauchyClip)},
		{"combined p below alpha", []judge.LayerP{kbf(0.001), fc(0.5)}, nil, judge.ResultReject, "p_audit_below_alpha", 2, stats.CauchyCombine([]float64{0.001, 0.5}, th.CauchyClip)},
		{"hard evidence", []judge.LayerP{kbf(0.5), fc(0.4)}, []string{judge.HardL1Mismatch, "", judge.HardL1Mismatch, judge.HardL0Failed}, judge.ResultReject, "hard_evidence", 2, stats.CauchyCombine([]float64{0.5, 0.4}, th.CauchyClip)},
		// KBF without any disagreement (p = 1) no longer masks strong FC
		// evidence: it enters the combination as 0.99.
		{"p = 1 does not mask another layer", []judge.LayerP{kbf(1), fc(1e-6)}, nil, judge.ResultReject, "p_audit_below_alpha", 2, stats.CauchyCombineClipped([]float64{0.99, 1e-6}, th.CauchyClip, 1)},
		{"two layers at p = 1", []judge.LayerP{kbf(1), fc(1)}, nil, judge.ResultPass, "valid_layers", 2, 0.99},
		{"one valid layer", []judge.LayerP{kbf(0.5), {Layer: judge.LayerFC, P: 0.001}}, nil, judge.ResultInconclusive, "too_few_valid_layers", 1, 0.5},
		{"one valid layer can still reject", []judge.LayerP{kbf(0.001), kbf(0.9)}, nil, judge.ResultReject, "p_audit_below_alpha", 1, stats.CauchyCombine([]float64{0.001}, th.CauchyClip)},
		{"a valid layer without a probability", []judge.LayerP{kbf(math.NaN()), fc(0.4)}, nil, judge.ResultInconclusive, "too_few_valid_layers", 1, 0.4},
		{"no valid layer", nil, nil, judge.ResultInconclusive, "too_few_valid_layers", 0, 1},
	}
	for _, c := range cases {
		d := judge.Decide(c.layers, c.hard, th)
		assert.Equal(t, c.result, d.Result, c.name)
		assert.Equal(t, c.reason, d.Reason, c.name)
		assert.Equal(t, c.valid, d.ValidLayers, c.name)
		assert.InEpsilon(t, c.pAudit, d.PAudit, referenceTolerance, c.name)
		assert.NotNil(t, d.HardEvidence, c.name)
	}
	untruncated := th
	untruncated.CauchyUpperClip = 1 - th.CauchyClip
	masked := judge.Decide([]judge.LayerP{kbf(1), fc(1e-6)}, nil, untruncated)
	assert.Equal(t, judge.ResultPass, masked.Result, "clipped only at 1 - 1e-15, p = 1 cancels p = 1e-6")
	assert.Greater(t, masked.PAudit, 0.99)
	assert.Equal(t, []string{judge.HardL0Failed, judge.HardL1Mismatch}, judge.Decide(nil, []string{judge.HardL1Mismatch, judge.HardL0Failed, judge.HardL1Mismatch}, th).HardEvidence)
	assert.Equal(t, judge.HardL0Failed, judge.L0HardEvidence(probe.L0Failed))
	assert.Equal(t, judge.HardL0Mismatch, judge.L0HardEvidence(probe.L0Mismatch))
	assert.Empty(t, judge.L0HardEvidence(probe.L0RequestModified))

	// κ = ½: e = ½·p^(−½). 1e-4 gives 50; 0.0625 then gives 2, reaching
	// the alarm level 1/α = 100 exactly; p = 1 halves it again.
	steps := []struct {
		p     float64
		m     float64
		alarm bool
	}{{1e-4, 50, false}, {0.0625, 100, true}, {1, 50, false}, {math.NaN(), 50, false}}
	m := 0.0
	for _, s := range steps {
		var alarm bool
		m, alarm = judge.UpdateEValue(m, s.p, th)
		assert.InEpsilon(t, s.m, m, referenceTolerance, "p=%v", s.p)
		assert.Equal(t, s.alarm, alarm, "p=%v", s.p)
	}
	m, _ = judge.UpdateEValue(math.NaN(), 1e-4, th)
	assert.InEpsilon(t, 50, m, referenceTolerance, "a NaN monitor restarts")
	m, alarm := judge.UpdateEValue(1e300, 1e-300, th)
	assert.Equal(t, 1e300, m, "the monitor stays finite")
	assert.True(t, alarm)

	// m = 4 (the NaN counts as p = 1): adjusted 0.004, 0.08, 0.667, 1.
	assert.Equal(t, []bool{true, false, false, false}, judge.DailyBH([]float64{0.001, 0.04, 0.5, math.NaN()}, th))

	lineup := judge.JudgeLineup([]float64{0.1, 0.2, 0.3, 0.4}, th)
	assertReference(t, "1.48345962294629496144819851513e-1", lineup.P)
	assert.Equal(t, judge.LayerP{Layer: judge.LayerLineup, P: lineup.P, Valid: true}, lineup.Layer())
	lineup = judge.JudgeLineup([]float64{0.5, math.NaN(), 0, 1.2, 0.3}, th)
	assert.Equal(t, [2]int{2, 3}, [2]int{lineup.K, lineup.Invalid})
	assert.Equal(t, "too_few_turns", lineup.Reason)
	assert.True(t, lineup.Inconclusive)
}

// TestEstimateMix checks the substitution-rate estimate: the disagreement
// rate over the valid answers of both KBF rounds (the first observation of
// an item in a round counts), ε̂ = (r̄ − r0)/(g1 − r0) with a seeded
// bootstrap that resamples whole items (both rounds together), and its
// unbiasedness under per-request routing.
func TestEstimateMix(t *testing.T) {
	th := judge.DefaultThresholds()
	obs := []judge.KBFObs{
		{ItemID: "i1", Round: judge.KBFFirstRound, RequestID: 1, Valid: true},
		{ItemID: "i1", Round: judge.KBFSecondRound, RequestID: 5, Valid: true},
		{ItemID: "i2", Round: judge.KBFFirstRound, RequestID: 1, Valid: true, Match: true},
		{ItemID: "i2", Round: judge.KBFSecondRound, RequestID: 6, Valid: true},
		{ItemID: "i3", Round: judge.KBFFirstRound, RequestID: 2},
		{ItemID: "i3", Round: judge.KBFFirstRound, RequestID: 3, Valid: true},
		{ItemID: "i3", Round: judge.KBFSecondRound, RequestID: 6, Valid: true, Match: true},
		{ItemID: "i4", Round: judge.KBFFirstRound, RequestID: 2, Valid: true},
		{ItemID: "i4", Round: 3, RequestID: 7, Valid: true},
	}
	in := judge.MixInput{Obs: obs, R0: 0.2, G1: 0.9}
	got := judge.EstimateMix(in, th, stats.NewSeededRand(9))
	assert.True(t, got.Valid)
	// Valid first answers: i1, i2, i4 (i3's first answer is invalid; its
	// repeat in round 1 and i4's round 3 do not count); round 2: i1, i2, i3.
	assert.Equal(t, [2]int{6, 4}, [2]int{got.N, got.Blocks})
	assert.InEpsilon(t, 4.0/6, got.RBar, referenceTolerance)
	assert.InEpsilon(t, (4.0/6-0.2)/(0.9-0.2), got.Eps, referenceTolerance)
	assert.True(t, got.Lo <= got.Eps && got.Eps <= got.Hi && got.Lo < got.Hi, "%+v", got)
	// The bootstrap blocks are the items in id order, each holding both of
	// its rounds (disagreement 1), not the requests.
	lo, hi := stats.BlockBootstrap([][]float64{{1, 1}, {0, 1}, {0}, {1}}, func(sample []float64) float64 {
		var sum float64
		for _, v := range sample {
			sum += v
		}
		return stats.MixEstimate(sum/float64(len(sample)), 0.2, 0.9)
	}, th.MixBootstrapB, th.MixConf, stats.NewSeededRand(9))
	assert.Equal(t, [2]float64{lo, hi}, [2]float64{got.Lo, got.Hi})
	assert.Equal(t, got, judge.EstimateMix(in, th, stats.NewSeededRand(9)), "the estimate is reproducible from the seed")

	invalid := []struct {
		in     judge.MixInput
		reason string
	}{
		{judge.MixInput{R0: 0.2, G1: 0.9}, "no_answers"},
		{judge.MixInput{Obs: obs, R0: 0.6, G1: 0.6}, "invalid_reference_rates"},
		{judge.MixInput{Obs: []judge.KBFObs{obs[0], obs[1]}, R0: 0.2, G1: 0.9}, "too_few_blocks"},
	}
	for _, c := range invalid {
		got := judge.EstimateMix(c.in, th, stats.NewSeededRand(9))
		assert.False(t, got.Valid, c.reason)
		assert.Equal(t, c.reason, got.Reason)
	}

	// Per-request routing: 60 items asked once per round, one item per
	// request, every request answered by the substitute with probability ε.
	// The honest disagreements sit on 10 borderline items (rate 0.3 there,
	// 0 elsewhere: r0 = 0.05); the substitute disagrees at g1 = 0.6. The
	// mean estimate over many audits is ε (the share of items disagreeing in
	// both rounds, spec §9.6, would grow like ε² instead).
	th.MixBootstrapB = 100
	rng := stats.NewSeededRand(2027)
	const audits = 1000
	for _, eps := range []float64{0.1, 0.3, 0.5} {
		var sum float64
		for range audits {
			answers := make([]judge.KBFObs, 0, 120)
			for round := judge.KBFFirstRound; round <= judge.KBFSecondRound; round++ {
				for item := range 60 {
					disagree := 0.0
					if item < 10 {
						disagree = 0.3
					}
					if rng.Float64() < eps {
						disagree = 0.6
					}
					answers = append(answers, judge.KBFObs{ItemID: strconv.Itoa(item), Round: round, RequestID: len(answers), Valid: true, Match: rng.Float64() >= disagree})
				}
			}
			r := judge.EstimateMix(judge.MixInput{Obs: answers, R0: 0.05, G1: 0.6}, th, rng)
			require.True(t, r.Valid)
			sum += r.Eps
		}
		assert.InDelta(t, eps, sum/audits, 0.01, "mean ε̂ at ε = %v", eps)
	}
}

// TestNextModelState checks the public state rules of spec §4.2: three
// passes in seven days for "consistent", a REJECT pending until a
// confirmation audit with other batches, "inconsistent" only after a
// confirmed REJECT and until three consecutive passes with the incident
// handled, and a stale baseline giving "insufficient" (§8.5).
func TestNextModelState(t *testing.T) {
	const day = int64(24 * 60 * 60)
	now := 100 * day
	th := judge.DefaultThresholds()
	run := func(daysAgo float64, result string, batches ...string) judge.RunSummary {
		return judge.RunSummary{At: now - int64(daysAgo*float64(day)), Result: result, BatchIDs: batches}
	}
	confirm := func(r judge.RunSummary) judge.RunSummary { r.Confirm = true; return r }
	dismissed := func(r judge.RunSummary) judge.RunSummary { r.BHDismissed = true; return r }
	pass, reject, inconclusive := judge.ResultPass, judge.ResultReject, judge.ResultInconclusive
	threePasses := []judge.RunSummary{run(5, pass, "b0"), run(4, pass, "b0"), run(3, pass, "b0")}
	cases := []struct {
		name    string
		runs    []judge.RunSummary
		fresh   bool
		open    bool
		current string
		state   string
		reason  string
	}{
		{"three passes", threePasses, true, false, "", judge.StateConsistent, "passes_in_window"},
		{"an inconclusive audit is not a pass", []judge.RunSummary{run(5, pass), run(4, inconclusive), run(3, pass)}, true, false, "", judge.StateInsufficient, "too_few_passes"},
		{"a pass older than seven days", []judge.RunSummary{run(8, pass), run(4, pass), run(3, pass)}, true, false, "", judge.StateInsufficient, "too_few_passes"},
		{"a run after now is ignored", []judge.RunSummary{run(5, pass), run(4, pass), run(-1, pass)}, true, false, "", judge.StateInsufficient, "too_few_passes"},
		{"stale baseline", threePasses, false, false, "", judge.StateInsufficient, "baseline_stale"},
		{"a reject waits for review", append(slices.Clone(threePasses), run(2, reject, "b1")), true, false, "", judge.StatePendingReview, "review_pending"},
		{"a reject dismissed by the daily BH pass does not show but blocks consistent", append(slices.Clone(threePasses), dismissed(run(2, reject, "b1"))), true, false, "", judge.StateInsufficient, "review_unconfirmed"},
		{"a passing confirmation handles a dismissed reject", append(slices.Clone(threePasses), dismissed(run(2, reject, "b1")), confirm(run(1, pass, "b2"))), true, false, "", judge.StateConsistent, "passes_in_window"},
		{"a dismissed reject can still be confirmed", append(slices.Clone(threePasses), dismissed(run(2, reject, "b1")), confirm(run(1, reject, "b2"))), true, false, "", judge.StateInconsistent, "confirmed_reject"},
		{"a passing confirmation with other batches ends the review",
			[]judge.RunSummary{run(5, pass, "b0"), run(4, pass, "b0"), run(3, reject, "b1"), confirm(run(2, pass, "b2"))}, true, false, "", judge.StateConsistent, "passes_in_window"},
		{"a confirmation that reuses a batch does not count",
			[]judge.RunSummary{run(5, pass), run(4, pass), run(3, reject, "b1"), confirm(run(2, reject, "b1", "b2"))}, true, false, "", judge.StatePendingReview, "review_pending"},
		{"an ordinary audit does not end the review",
			[]judge.RunSummary{run(3, reject, "b1"), run(2, pass, "b2"), run(1, pass, "b2"), run(0.5, pass, "b2")}, true, false, "", judge.StatePendingReview, "review_pending"},
		{"a confirmed reject", []judge.RunSummary{run(3, reject, "b1"), confirm(run(2, reject, "b2"))}, false, true, "", judge.StateInconsistent, "confirmed_reject"},
		{"inconsistent until three passes", []judge.RunSummary{run(3, pass), run(2, pass)}, true, false, judge.StateInconsistent, judge.StateInconsistent, "awaiting_clear_passes"},
		{"a non-pass restarts the count", []judge.RunSummary{run(4, pass), run(3, pass), run(2, inconclusive), run(1, pass)}, true, false, judge.StateInconsistent, judge.StateInconsistent, "awaiting_clear_passes"},
		{"the incident must be handled", threePasses, true, true, judge.StateInconsistent, judge.StateInconsistent, "incident_open"},
		{"three passes with the incident handled", threePasses, true, false, judge.StateInconsistent, judge.StateConsistent, "passes_in_window"},
	}
	for _, c := range cases {
		state, reason := judge.NextModelState(judge.StateInput{Now: now, Runs: c.runs, BaselineFresh: c.fresh, IncidentOpen: c.open, Current: c.current}, th)
		assert.Equal(t, [2]string{c.state, c.reason}, [2]string{state, reason}, c.name)
	}

	// An episode confirmed within the replayed runs ends only once an
	// incident was handled at or after its confirmation: an older incident,
	// or none, is not the one spec §4.2 asks to be handled.
	confirmedThenPasses := []judge.RunSummary{run(6, reject, "a"), confirm(run(6, reject, "b")), run(5, pass, "c"), run(4, pass, "c"), run(3, pass, "c")}
	for _, c := range []struct {
		name     string
		current  string
		resolved int64
		state    string
		reason   string
	}{
		{"no incident yet", "", 0, judge.StateInconsistent, "confirmed_reject"},
		{"an older incident", "", now - 7*day, judge.StateInconsistent, "confirmed_reject"},
		{"the incident handled after the confirmation", "", now - 5*day, judge.StateConsistent, "passes_in_window"},
		{"stored inconsistent, incident handled", judge.StateInconsistent, now - 2*day, judge.StateConsistent, "passes_in_window"},
	} {
		state, reason := judge.NextModelState(judge.StateInput{Now: now, Runs: confirmedThenPasses, BaselineFresh: true, IncidentResolvedAt: c.resolved, Current: c.current}, th)
		assert.Equal(t, [2]string{c.state, c.reason}, [2]string{state, reason}, c.name)
	}
	assert.True(t, judge.IsBaselineFresh(now-14*day, now, th))
	assert.False(t, judge.IsBaselineFresh(now-14*day-1, now, th))
	assert.False(t, judge.IsBaselineFresh(0, now, th))
}

// TestReview checks judge.Review (dr §9.4): the open review and the
// episode after the same replay as NextModelState, with positions into the
// unsorted input, and that it agrees with NextModelState on whether a
// review shows as pending_review.
func TestReview(t *testing.T) {
	const day = int64(24 * 60 * 60)
	now := 100 * day
	th := judge.DefaultThresholds()
	at := func(daysAgo float64) int64 { return now - int64(daysAgo*float64(day)) }
	run := func(daysAgo float64, result string, batches ...string) judge.RunSummary {
		return judge.RunSummary{At: at(daysAgo), Result: result, BatchIDs: batches}
	}
	confirm := func(r judge.RunSummary) judge.RunSummary { r.Confirm = true; return r }
	dismissed := func(r judge.RunSummary) judge.RunSummary { r.BHDismissed = true; return r }
	pass, reject, inconclusive := judge.ResultPass, judge.ResultReject, judge.ResultInconclusive
	closed := judge.ReviewInfo{BatchIDs: []string{}, Runs: []int{}}
	cases := []struct {
		name     string
		runs     []judge.RunSummary
		current  string
		resolved int64
		want     judge.ReviewInfo
	}{
		{"no runs", nil, "", 0, closed},
		{"passes only", []judge.RunSummary{run(3, pass, "a"), run(2, pass, "a")}, "", 0, closed},
		{"a reject opens a review", []judge.RunSummary{run(3, pass, "a"), run(2, reject, "b", "c")}, "", 0,
			judge.ReviewInfo{Open: true, Shown: true, Since: at(2), BatchIDs: []string{"b", "c"}, Runs: []int{1}}},
		{"rejects join, given out of order; one shown is enough",
			[]judge.RunSummary{run(1, reject, "c", "d"), run(4, pass, "a"), dismissed(run(2, reject, "b", "c"))}, "", 0,
			judge.ReviewInfo{Open: true, Shown: true, Since: at(2), BatchIDs: []string{"b", "c", "d"}, Runs: []int{2, 0}}},
		{"only dismissed rejects", []judge.RunSummary{dismissed(run(2, reject, "b"))}, "", 0,
			judge.ReviewInfo{Open: true, Since: at(2), BatchIDs: []string{"b"}, Runs: []int{0}}},
		{"a confirm on a reused batch joins the review",
			[]judge.RunSummary{run(3, reject, "b"), confirm(run(2, reject, "b", "e")), confirm(run(1, inconclusive, "f"))}, "", 0,
			judge.ReviewInfo{Open: true, Shown: true, Since: at(3), BatchIDs: []string{"b", "e"}, Runs: []int{0, 1}}},
		{"a passing confirm closes the review", []judge.RunSummary{run(3, reject, "b"), confirm(run(2, pass, "c"))}, "", 0, closed},
		{"a confirmed reject opens an episode",
			[]judge.RunSummary{confirm(run(2, reject, "c")), run(3, reject, "b"), run(1, pass, "d")}, "", 0,
			judge.ReviewInfo{BatchIDs: []string{}, Runs: []int{}, EpisodeOpen: true, ConfirmedAt: at(2), Confirmed: []int{1, 0}}},
		{"an episode carried in by the stored state", []judge.RunSummary{run(1, pass, "d")}, judge.StateInconsistent, 0,
			judge.ReviewInfo{BatchIDs: []string{}, Runs: []int{}, EpisodeOpen: true}},
		{"a cleared episode, then a new review",
			[]judge.RunSummary{run(5, pass, "a"), run(4, pass, "a"), run(3, pass, "a"), run(2, reject, "g")}, judge.StateInconsistent, at(6),
			judge.ReviewInfo{Open: true, Shown: true, Since: at(2), BatchIDs: []string{"g"}, Runs: []int{3}}},
		{"a run after now is ignored", []judge.RunSummary{run(-1, reject, "b")}, "", 0, closed},
	}
	for _, c := range cases {
		in := judge.StateInput{Now: now, Runs: c.runs, BaselineFresh: true, IncidentResolvedAt: c.resolved, Current: c.current}
		got := judge.Review(in, th)
		assert.Equal(t, c.want, got, c.name)
		state, _ := judge.NextModelState(in, th)
		assert.Equal(t, got.EpisodeOpen, state == judge.StateInconsistent, c.name)
		if !got.EpisodeOpen {
			assert.Equal(t, got.Open && got.Shown, state == judge.StatePendingReview, c.name)
		}
	}
}

// TestThresholdsValidate checks that a method version cannot carry a
// threshold outside its meaningful range (NaN included).
func TestThresholdsValidate(t *testing.T) {
	require.NoError(t, judge.DefaultThresholds().Validate())
	for name, edit := range map[string]func(*judge.Thresholds){
		"alpha_audit":       func(th *judge.Thresholds) { th.AlphaAudit = 0 },
		"bh_q":              func(th *judge.Thresholds) { th.BHQ = 0.6 },
		"e_value_kappa":     func(th *judge.Thresholds) { th.EValueKappa = math.NaN() },
		"kbf_min_valid":     func(th *judge.Thresholds) { th.KBFMinValid = 0 },
		"mix_bootstrap_b":   func(th *judge.Thresholds) { th.MixBootstrapB = 50 },
		"fc_permutations":   func(th *judge.Thresholds) { th.FCPermutations = 10 },
		"cauchy_upper_clip": func(th *judge.Thresholds) { th.CauchyUpperClip = 1 },
	} {
		th := judge.DefaultThresholds()
		edit(&th)
		var message *common.Message
		require.ErrorAs(t, th.Validate(), &message, name)
		assert.Equal(t, "Fingerprint threshold {{name}} is out of range", message.Key)
		assert.Equal(t, name, message.Params["name"])
	}
}

// TestCanonicalJSON checks RFC 8785 (JCS): the RFC's own sample, member
// order by UTF-16 code units, ECMAScript number formatting (Appendix B
// vectors) and the I-JSON rejections that keep hashes stable.
func TestCanonicalJSON(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		// RFC 8785 §3.2.2.
		{common.RawMessage(`{
  "numbers": [333333333.33333329, 1E30, 4.50, 2e-3, 0.000000000000000000000000001],
  "string": "\u20ac$\u000F\u000aA'\u0042\u0022\u005c\\\"\/",
  "literals": [null, true, false]
}`), `{"literals":[null,true,false],"numbers":[333333333.3333333,1e+30,4.5,0.002,1e-27],"string":"€$\u000f\nA'B\"\\\\\"/"}`},
		// RFC 8785 §3.2.3: sorted by UTF-16 code units, so U+1F600 (a
		// surrogate pair) sorts before U+FB33.
		{common.RawMessage(`{"\u20ac":"Euro Sign","\r":"Carriage Return","\ufb33":"Hebrew Letter Dalet With Dagesh","1":"One","\ud83d\ude00":"Emoji: Grinning Face","\u0080":"Control","\u00f6":"Latin Small Letter O With Diaeresis"}`),
			"{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\",\"\u00f6\":\"Latin Small Letter O With Diaeresis\",\"\u20ac\":\"Euro Sign\",\"\U0001F600\":\"Emoji: Grinning Face\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}"},
		{common.RawMessage(`[1000000000000000000000, 1E21, 1e20, 9007199254740992, -0, 0.0, 1e-7, 0.000001, 5e-324, -1.7976931348623157e308]`),
			`[1e+21,1e+21,100000000000000000000,9007199254740992,0,0,1e-7,0.000001,5e-324,-1.7976931348623157e+308]`},
		{math.Float64frombits(0x44b52d02c7e14af6), "1e+23"},
		{math.Float64frombits(0x444b1ae4d6e2ef4f), "999999999999999900000"},
		{math.Float64frombits(0x3eb0c6f7a0b5ed8c), "9.999999999999997e-7"},
		{math.Float64frombits(0x41b3de4355555557), "333333333.33333343"},
		{math.Float64frombits(0xbecbf647612f3696), "-0.0000033333333333333333"},
		// Struct fields follow the tags; HTML characters stay unescaped.
		{struct {
			B string `json:"b"`
			A int    `json:"a"`
		}{B: "<&>\u2028", A: 3}, "{\"a\":3,\"b\":\"<&>\u2028\"}"},
		{common.RawMessage(" { } "), "{}"},
		{nil, "null"},
	}
	for _, c := range cases {
		got, err := CanonicalJSON(c.in)
		require.NoError(t, err, "%v", c.in)
		assert.Equal(t, c.want, string(got), "%v", c.in)
	}
	for name, bad := range map[string]any{
		"duplicate member":          common.RawMessage(`{"a":1,"a":2}`),
		"lone high surrogate":       common.RawMessage(`"\ud800"`),
		"reversed surrogates":       common.RawMessage(`"\udc00\ud800"`),
		"surrogate before a letter": common.RawMessage(`"\ud800\u0041"`),
		"2^53 + 1":                  common.RawMessage(`9007199254740993`),
		"uint64 seed":               uint64(0x9E3779B97F4A7C15),
		"overflow":                  common.RawMessage(`1e400`),
		"NaN":                       math.NaN(),
		"too deep":                  common.RawMessage(strings.Repeat("[", 600) + strings.Repeat("]", 600)),
	} {
		_, err := CanonicalJSON(bad)
		assert.Error(t, err, name)
	}
}

// TestMerkleRoot checks the RFC 6962 tree hash against the published
// certificate-transparency test vectors and the empty tree.
func TestMerkleRoot(t *testing.T) {
	leaves := [][]byte{{}, {0x00}, {0x10}, {0x20, 0x21}, {0x30, 0x31}, {0x40, 0x41, 0x42, 0x43},
		{0x50, 0x51, 0x52, 0x53, 0x54, 0x55, 0x56, 0x57},
		{0x60, 0x61, 0x62, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69, 0x6a, 0x6b, 0x6c, 0x6d, 0x6e, 0x6f}}
	roots := []string{
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"6e340b9cffb37a989ca544e6bb780a2c78901d3fb33738768511a30617afa01d",
		"fac54203e7cc696cf0dfcb42c92a1d9dbaf70ad9e621f4bd8d98662f00e3c125",
		"aeb6bcfe274b70a14fb067a5e5578264db0fa9b51af5e0ba159158f329e06e77",
		"d37ee418976dd95753c1c73862b9398fa2a2cf9b4ff0fdfe8b30cd95209614b7",
		"4e3bbb1f7b478dcfe71fb631631519a3bca12c9aefca1612bfce4c13a86264d4",
		"76e67dadbcdf1e10e1b74ddc608abd2f98dfb16fbce75277b5232a127f2087ef",
		"ddb89be403809e325750d3d263cd78929c2942b7942a34b77e122c9594a74c8c",
		"5dc9da79a70659a9ad559cb701ded9a2ab9d823aad2f4960cfe370eff4604328",
	}
	for n, want := range roots {
		root := MerkleRoot(leaves[:n])
		assert.Equal(t, want, hex.EncodeToString(root[:]), "%d leaves", n)
	}
	leaf := LeafHash([]byte{})
	assert.Equal(t, roots[1], hex.EncodeToString(leaf[:]))
}

// TestSecretBox checks the sealed format, tamper detection and where the
// data key comes from.
func TestSecretBox(t *testing.T) {
	key := bytes.Repeat([]byte{0xab}, 32)
	box, err := NewSecretBox(key)
	require.NoError(t, err)
	plain := []byte(`{"subject":"secret probe item"}`)
	sealed, err := box.Seal(plain)
	require.NoError(t, err)
	again, err := box.Seal(plain)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(sealed, "fpenc:v1:"))
	assert.NotEqual(t, sealed, again, "every seal uses a fresh nonce")
	assert.NotContains(t, sealed, "secret probe item")
	opened, err := box.Open(sealed)
	require.NoError(t, err)
	assert.Equal(t, plain, opened)

	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, "fpenc:v1:"))
	require.NoError(t, err)
	raw[len(raw)-1] ^= 1
	_, err = box.Open("fpenc:v1:" + base64.StdEncoding.EncodeToString(raw))
	assert.ErrorIs(t, err, ErrSealedDataUnreadable)
	other, err := NewSecretBox(bytes.Repeat([]byte{0xcd}, 32))
	require.NoError(t, err)
	_, err = other.Open(sealed)
	assert.ErrorIs(t, err, ErrSealedDataUnreadable, "another key cannot open it")
	for _, bad := range []string{"", "plain text", "fpenc:v1:!!!", "fpenc:v1:" + base64.StdEncoding.EncodeToString([]byte("short"))} {
		_, err = box.Open(bad)
		assert.ErrorIs(t, err, ErrSealedDataInvalid, "%q", bad)
	}
	_, err = NewSecretBox(key[:16])
	assert.ErrorIs(t, err, ErrDataKeyInvalid)

	prevSecret, prevFromEnv := common.CryptoSecret, common.CryptoSecretFromEnv
	t.Cleanup(func() { common.CryptoSecret, common.CryptoSecretFromEnv = prevSecret, prevFromEnv })
	common.CryptoSecret, common.CryptoSecretFromEnv = "test crypto secret", false
	t.Setenv(DataKeyEnv, "")
	_, err = DataKey()
	assert.ErrorIs(t, err, ErrDataKeyMissing, "a CRYPTO_SECRET that may change on restart is not used")
	_, err = Seal(plain)
	assert.ErrorIs(t, err, ErrDataKeyMissing)

	// HKDF-SHA256(CRYPTO_SECRET, no salt, "new-api fingerprint data v1"),
	// computed independently.
	common.CryptoSecretFromEnv = true
	derived, err := DataKey()
	require.NoError(t, err)
	assert.Equal(t, "5239cd73b1ca3341332736406cce34c2a3ad526aa8e4ce3b328484fecb1b509c", hex.EncodeToString(derived))

	for _, text := range []string{hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key)} {
		t.Setenv(DataKeyEnv, text)
		got, err := DataKey()
		require.NoError(t, err)
		assert.Equal(t, key, got, "FINGERPRINT_DATA_KEY wins over CRYPTO_SECRET")
	}
	sealed, err = Seal(plain)
	require.NoError(t, err)
	opened, err = box.Open(sealed)
	require.NoError(t, err)
	assert.Equal(t, plain, opened)
	t.Setenv(DataKeyEnv, hex.EncodeToString(key[:31]))
	_, err = DataKey()
	assert.ErrorIs(t, err, ErrDataKeyInvalid)
}

// Upstream bodies recorded in phase 0, trimmed: model names
// replaced, signatures and texts cut.
const (
	// fixtureOpenAIChat: official chat completion (reasoning tokens reported).
	fixtureOpenAIChat = `{"id":"chatcmpl-test1","object":"chat.completion","created":1796625246,"model":"model-a","choices":[{"index":0,"message":{"role":"assistant","content":"Hi! How can I help?","refusal":null,"annotations":[]},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":20,"total_tokens":27,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":4,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}},"service_tier":"default","system_fingerprint":null}`
	// fixtureOpenAIChat400: official rejection of an unsupported reasoning effort.
	fixtureOpenAIChat400 = `{"error":{"message":"Unsupported value: 'reasoning_effort' does not support 'none' with this model. Supported values are: 'low', 'medium', 'high', and 'xhigh'.","type":"invalid_request_error","param":"reasoning_effort","code":"unsupported_value"}}`
	// fixtureOpenAIResponsesMint: Responses answer with an encrypted reasoning item and a tool call (item cut).
	fixtureOpenAIResponsesMint = `{"id":"resp_08ccfb7079ff859a016b165a52afc887d1b37d71254c5b1b63","object":"response","status":"completed","incomplete_details":null,"error":null,"model":"model-a","output":[{"content":[],"encrypted_content":"gAAAAABrFlpSKM7gc6d6AzKWR2GfxyGXkM84sQmGkFmuuTxrk549BUHcfNdh-aghJDu9Tbt3","id":"rs_08ccfb7079ff859a016b165a52e89c87d189684d873913dbcf","summary":[],"type":"reasoning"},{"arguments":"{\"city\":\"Tokyo\"}","call_id":"call_2ef71cc6526340bab95fcac490b601a8","id":"fc_08ccfb7079ff859a016b165a52f9c087d192bf2ae33ba8d2de","name":"get_time","status":"completed","type":"function_call"}],"usage":{"input_tokens":85,"input_tokens_details":{"cache_write_tokens":0,"cache_write_tokens_details":{"ttl_12h_tokens":0,"ttl_30m_tokens":0},"cached_tokens":0},"output_tokens":34,"output_tokens_details":{"reasoning_tokens":14},"total_tokens":119},"input_transformations":[]}`
	// fixtureOpenAICount: free input-token count.
	fixtureOpenAICount = `{"object":"response.input_tokens","input_tokens":16}`
	// fixtureOpenAICount400: count of a tampered encrypted item.
	fixtureOpenAICount400 = `{"error":{"message":"The encrypted content for item rs_006923f1142ec43b016b165a97d06487d1bf139fa4a84303db could not be verified. Reason: Encrypted content could not be decrypted or parsed.","type":"invalid_request_error","param":null,"code":"invalid_encrypted_content"}}`
	// fixtureRouterChatPadded: router chat answer padded with whitespace, with a signed reasoning text and a cost.
	fixtureRouterChatPadded = `
         

         
{"id":"gen-test-5","object":"chat.completion","created":1796629344,"model":"vendor-x/model-y","provider":"Anthropic","system_fingerprint":null,"service_tier":"default","choices":[{"index":0,"logprobs":null,"finish_reason":"stop","native_finish_reason":"end_turn","message":{"role":"assistant","content":"[\"I'm cleaning up my science study notes before the exam and","refusal":null,"reasoning":null,"reasoning_details":[{"type":"reasoning.text","signature":"CAQS8g8KEAgUGAI4AUIIdGhpbmtpbmcSDLMSeyWmQxDLbaJlThoMbAx94dKN1ia1","format":"reasoning-v1","index":0}]}}],"usage":{"prompt_tokens":249,"completion_tokens":809,"total_tokens":1058,"cost":0.0004294,"is_byok":false,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0,"audio_tokens":0,"video_tokens":0},"cost_details":{"upstream_inference_cost":0.0004294,"upstream_inference_prompt_cost":2.49e-05,"upstream_inference_completions_cost":0.0004045},"completion_tokens_details":{"reasoning_tokens":528,"image_tokens":0,"audio_tokens":0}}}`
	// fixtureRouterChatToolCall: router chat tool call with an encrypted reasoning item.
	fixtureRouterChatToolCall = `{"id":"gen-test-6","object":"chat.completion","created":1796627575,"model":"vendor-x/model-y","provider":"Google AI Studio","system_fingerprint":null,"service_tier":"default","choices":[{"index":0,"logprobs":null,"finish_reason":"tool_calls","native_finish_reason":"STOP","message":{"role":"assistant","content":null,"refusal":null,"reasoning":null,"tool_calls":[{"type":"function","index":0,"id":"call_14822233638813736701","function":{"name":"get_time","arguments":"{\"city\":\"Tokyo\"}"}}],"reasoning_details":[{"type":"reasoning.encrypted","data":"Eq0BCqoBAVjVB3u5mk6qw4kKUSRblHw1fx10qPQMk/jHJoh1LNj6rUPvHMJJMROd","format":"reasoning-v1","id":"call_14822233638813736701","index":0}]}}],"usage":{"prompt_tokens":70,"completion_tokens":16,"total_tokens":86,"cost":0.0001125,"is_byok":false,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0,"audio_tokens":0,"video_tokens":0},"cost_details":{"upstream_inference_cost":0.0001125,"upstream_inference_prompt_cost":5.25e-05,"upstream_inference_completions_cost":6e-05},"completion_tokens_details":{"reasoning_tokens":0,"image_tokens":0,"audio_tokens":0}}}`
	// fixtureRouterMessages: router messages answer with thinking, text and tool use.
	fixtureRouterMessages = "{\"id\":\"msg_test7\",\"type\":\"message\",\"role\":\"assistant\",\"container\":null,\"content\":[{\"type\":\"thinking\",\"thinking\":\"I need the current time in Tokyo, so I'll call get_time with the city set to Tok\",\"signature\":\"CAQSxQcKEAgUGAI4AUIIdGhpbmtpbmcSDE31PypaURd+9No8CRoMcX09e0nxmRzu\"},{\"type\":\"text\",\"text\":\"The user wants the current local time in Tokyo. That's a single lookup, so I'll call `get_time` with \\\"Tokyo.\\\"\",\"citations\":[]},{\"type\":\"tool_use\",\"id\":\"toolu_01JKQFfZRYLGG3EsJBvXHkjH\",\"caller\":{\"type\":\"direct\"},\"name\":\"get_time\",\"input\":{\"city\":\"Tokyo\"}}],\"model\":\"vendor-x/model-y\",\"stop_reason\":\"tool_use\",\"stop_details\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":408,\"output_tokens\":192,\"output_tokens_details\":{\"thinking_tokens\":99},\"cache_creation_input_tokens\":0,\"cache_read_input_tokens\":0,\"cache_creation\":{\"ephemeral_5m_input_tokens\":0,\"ephemeral_1h_input_tokens\":0},\"inference_geo\":\"global\",\"server_tool_use\":null,\"service_tier\":\"standard\",\"speed\":\"standard\",\"cost\":0.0001368,\"is_byok\":false,\"cost_details\":{\"upstream_inference_cost\":0.0001368,\"upstream_inference_prompt_cost\":4.08e-05,\"upstream_inference_completions_cost\":9.6e-05}},\"context_management\":null,\"provider\":\"Anthropic\"}"
	// fixtureRouterProvider400: router error forwarding the provider error in metadata.raw.
	fixtureRouterProvider400 = `{"error":{"message":"This provider requires OpenRouter reasoning details to be preserved in each request. Please refer to our docs: https://openrouter.ai/docs/guides/best-practices/reasoning-tokens#preserving-reasoning-bl\u2026","code":400,"metadata":{"raw":"This provider requires OpenRouter reasoning details to be preserved in each request. Please refer to our docs: https://openrouter.ai/docs/guides/best-practices/reasoning-tokens#preserving-reasoning-blocks. Upstream error: {\n  \"error\": {\n    \"code\": 400,\n    \"message\": \"Invalid thought signature.\",\n    \"status\": \"INVALID_ARGUMENT\",\n    \"details\": [\n      {\n        \"@type\": \"type.googleapis.com/google.rpc.ErrorInfo\",\n        \"reason\": \"INVALID_THOUGHT_SIGNATURE\",\n        \"domain\": \"generativelanguage.googleapis.com\"\n      }\n    ]\n  }\n}\n","provider_name":"Google AI Studio","is_byok":false,"provider_error_code":"400"}}}`
	// fixtureRouterBlank: router 200 whose body is whitespace only.
	fixtureRouterBlank = `   `
)

// testAPIKey is the key of every executor under test; a response that
// echoes it must come back redacted.
const testAPIKey = "sk-test-0123456789abcdef"

// upstreamCapture is the last request an upstreamStub received.
type upstreamCapture struct {
	mu     sync.Mutex
	path   string
	query  string
	header http.Header
	body   map[string]any
	hits   int
}

func (c *upstreamCapture) last() (string, string, http.Header, map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path, c.query, c.header, c.body
}

// upstreamStub serves one fixed answer and records the request.
func upstreamStub(t *testing.T, status int, contentType string, headers map[string]string, body string) (*httptest.Server, *upstreamCapture) {
	t.Helper()
	capture := &upstreamCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capture.mu.Lock()
		capture.path, capture.query, capture.header = r.URL.Path, r.URL.RawQuery, r.Header.Clone()
		capture.body = nil
		_ = common.Unmarshal(raw, &capture.body)
		capture.hits++
		capture.mu.Unlock()
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, capture
}

// stubExecutor is a DirectExecutor of a valid configuration whose requests
// go to srv instead of the source's real origin.
func stubExecutor(t *testing.T, sourceType, vendor string, srv *httptest.Server) *DirectExecutor {
	t.Helper()
	cfg := DirectConfig{SourceType: sourceType, Vendor: vendor, APIKey: testAPIKey}
	if sourceType == SourceTypeOpenRouter {
		cfg.ProviderOnly = DefaultProviderOnly(vendor)
	}
	e, err := NewDirectExecutor(cfg, srv.Client())
	require.NoError(t, err)
	e.baseURL = srv.URL
	return e
}

// usageValues flattens a ProbeUsage into input, output, cached, reasoning
// (nil when not reported).
func usageValues(u ProbeUsage) []any {
	out := make([]any, 0, 4)
	for _, p := range []*int{u.Input, u.Output, u.Cached, u.Reasoning} {
		if p == nil {
			out = append(out, nil)
		} else {
			out = append(out, *p)
		}
	}
	return out
}

// TestDirectExecutorProtocols sends one request per protocol and source and
// checks both directions: the request each source expects (endpoint,
// credentials header, parameter names, provider pin) and the parsed answer
// (text, finish reason, usage, signatures, cost, error envelope, kept
// headers), on recorded upstream bodies.
func TestDirectExecutorProtocols(t *testing.T) {
	temperature := 0.7
	hi := []ProbeMessage{{Role: RoleUser, Content: "Hi"}}
	getTime := ProbeTool{Name: "get_time", Description: "Get the current local time in a city.", Parameters: map[string]any{"type": "object"}}
	cases := []struct {
		name               string
		sourceType, vendor string
		req                ProbeRequest
		status             int
		headers            map[string]string
		body               string
		wantErr            error
		check              func(t *testing.T, out ProbeResponse, path, query string, h http.Header, body map[string]any)
	}{
		{
			name: "official chat", sourceType: SourceTypeOfficial, vendor: VendorOpenAI,
			req: ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi, MaxTokens: 64,
				Params: ParamsProfile{ReasoningEffort: "none", Temperature: &temperature, OmitTemperature: true}},
			status: 200, body: fixtureOpenAIChat,
			headers: map[string]string{"X-Request-Id": "req_1", "Server": "cloudflare", "Cf-Ray": "a1-ORD", "X-Upstream-Trace-Id": "t-1",
				"Openai-Processing-Ms": "648", "Openai-Organization": "org-x", "X-Ratelimit-Remaining-Tokens": "99"},
			check: func(t *testing.T, out ProbeResponse, path, _ string, h http.Header, body map[string]any) {
				assert.Equal(t, "/v1/chat/completions", path)
				assert.Equal(t, "Bearer "+testAPIKey, h.Get("Authorization"))
				assert.Equal(t, map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "Hi"}},
					"max_completion_tokens": float64(64), "reasoning_effort": "none"}, body)
				assert.Equal(t, "Hi! How can I help?", out.Text)
				assert.Equal(t, FinishStop, out.FinishReason)
				assert.Equal(t, []any{7, 20, 0, 4}, usageValues(out.Usage))
				assert.Equal(t, map[string]string{"x-request-id": "req_1", "server": "cloudflare", "cf-ray": "a1-ORD", "x-upstream-trace-id": "t-1"}, out.Headers)
				assert.Equal(t, "choices,created,id,model,object,service_tier,system_fingerprint,usage{completion_tokens,completion_tokens_details,prompt_tokens,prompt_tokens_details,total_tokens}", out.Envelope)
				assert.Nil(t, out.CostUSD)
				assert.Nil(t, out.Error)
				assert.Zero(t, out.TTFT)
			},
		},
		{
			name: "official chat rejection", sourceType: SourceTypeOfficial, vendor: VendorOpenAI,
			req: ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi}, status: 400, body: fixtureOpenAIChat400,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, body map[string]any) {
				assert.NotContains(t, body, "max_completion_tokens", "a zero limit is left out")
				assert.Equal(t, 400, out.Status)
				require.NotNil(t, out.Error)
				assert.Equal(t, [3]string{"invalid_request_error", "unsupported_value", "Unsupported value: 'reasoning_effort' does not support 'none' with this model. Supported values are: 'low', 'medium', 'high', and 'xhigh'."},
					[3]string{out.Error.Type, out.Error.Code, out.Error.Message})
				assert.Equal(t, "reasoning_effort", out.Error.Param, "the refused parameter is named")
				assert.Equal(t, 400, out.Error.Status)
			},
		},
		{
			name: "official responses with a signed reasoning item", sourceType: SourceTypeOfficial, vendor: VendorOpenAI,
			req: ProbeRequest{Protocol: ProtocolOpenAIResponses, Model: "model-a", Messages: hi, MaxTokens: 64, Params: ParamsProfile{ReasoningEffort: "low"},
				Tools: []ProbeTool{getTime}, Include: []string{"reasoning.encrypted_content"}, RawHistory: common.RawMessage(`[{"type":"function_call_output","call_id":"c1","output":"12:34"}]`)},
			status: 200, body: fixtureOpenAIResponsesMint,
			check: func(t *testing.T, out ProbeResponse, path, _ string, _ http.Header, body map[string]any) {
				assert.Equal(t, "/v1/responses", path)
				assert.Equal(t, map[string]any{"model": "model-a", "store": false, "max_output_tokens": float64(64), "reasoning": map[string]any{"effort": "low"},
					"include": []any{"reasoning.encrypted_content"},
					"tools":   []any{map[string]any{"type": "function", "name": "get_time", "description": "Get the current local time in a city.", "parameters": map[string]any{"type": "object"}}},
					"input": []any{map[string]any{"role": "user", "content": "Hi"},
						map[string]any{"type": "function_call_output", "call_id": "c1", "output": "12:34"}}}, body)
				assert.Equal(t, FinishToolCalls, out.FinishReason)
				assert.Equal(t, "completed", out.NativeFinishReason)
				assert.Equal(t, []string{"gAAAAABrFlpSKM7gc6d6AzKWR2GfxyGXkM84sQmGkFmuuTxrk549BUHcfNdh-aghJDu9Tbt3"}, out.Signatures)
				assert.Equal(t, []any{85, 34, 0, 14}, usageValues(out.Usage))
				assert.Empty(t, out.Text)
			},
		},
		{
			name: "router chat padded with whitespace", sourceType: SourceTypeOpenRouter, vendor: VendorAnthropic,
			req: ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "vendor-x/model-y", Messages: hi, MaxTokens: 64,
				Params: ParamsProfile{ReasoningEffort: "low", Temperature: &temperature}},
			status: 200, body: fixtureRouterChatPadded, headers: map[string]string{"X-Generation-Id": "gen-test-5"},
			check: func(t *testing.T, out ProbeResponse, path, _ string, h http.Header, body map[string]any) {
				assert.Equal(t, "/api/v1/chat/completions", path)
				assert.Equal(t, "Bearer "+testAPIKey, h.Get("Authorization"))
				assert.Equal(t, map[string]any{"only": []any{"anthropic"}, "allow_fallbacks": false}, body["provider"])
				assert.Equal(t, map[string]any{"effort": "low"}, body["reasoning"])
				assert.Equal(t, float64(64), body["max_tokens"])
				assert.Equal(t, 0.7, body["temperature"])
				assert.NotContains(t, body, "max_completion_tokens")
				assert.True(t, strings.HasPrefix(string(out.Body), "\n"), "the raw body is kept as received")
				assert.Equal(t, "[\"I'm cleaning up my science study notes before the exam and", out.Text)
				assert.Equal(t, "Anthropic", out.Provider)
				require.NotNil(t, out.CostUSD)
				assert.Equal(t, 0.0004294, *out.CostUSD)
				assert.Nil(t, out.UpstreamCostUSD, "without BYOK usage.cost already includes the upstream cost")
				assert.Equal(t, []string{"CAQS8g8KEAgUGAI4AUIIdGhpbmtpbmcSDLMSeyWmQxDLbaJlThoMbAx94dKN1ia1"}, out.Signatures)
				assert.Equal(t, []any{249, 809, 0, 528}, usageValues(out.Usage))
				assert.Equal(t, "gen-test-5", out.Headers["x-generation-id"])
				assert.True(t, strings.HasPrefix(out.Envelope, "choices,created,id,model,object,provider,"), out.Envelope)
			},
		},
		{
			name: "router chat tool call", sourceType: SourceTypeOpenRouter, vendor: VendorGoogle,
			req:    ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "vendor-x/model-y", Messages: hi, Tools: []ProbeTool{{Name: "get_time"}}},
			status: 200, body: fixtureRouterChatToolCall,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, body map[string]any) {
				assert.Equal(t, map[string]any{"only": []any{"google-ai-studio"}, "allow_fallbacks": false}, body["provider"])
				assert.Equal(t, []any{map[string]any{"type": "function", "function": map[string]any{"name": "get_time"}}}, body["tools"])
				assert.Equal(t, FinishToolCalls, out.FinishReason)
				assert.Equal(t, []string{"Eq0BCqoBAVjVB3u5mk6qw4kKUSRblHw1fx10qPQMk/jHJoh1LNj6rUPvHMJJMROd"}, out.Signatures)
				assert.Equal(t, []any{70, 16, 0, 0}, usageValues(out.Usage))
				assert.Equal(t, "Google AI Studio", out.Provider)
			},
		},
		{
			// Billed to the account's own provider key: usage.cost is only the
			// router's fee, the provider's charge is in cost_details.
			name: "router chat billed to the account's provider key", sourceType: SourceTypeOpenRouter, vendor: VendorOpenAI,
			req:    ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "vendor-x/model-y", Messages: hi},
			status: 200, body: `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"cost":0,"is_byok":true,"cost_details":{"upstream_inference_cost":0.25}}}`,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				require.NotNil(t, out.CostUSD)
				require.NotNil(t, out.UpstreamCostUSD)
				assert.Equal(t, [2]float64{0, 0.25}, [2]float64{*out.CostUSD, *out.UpstreamCostUSD})
			},
		},
		{
			name: "router responses billed to the account's provider key", sourceType: SourceTypeOpenRouter, vendor: VendorOpenAI,
			req:    ProbeRequest{Protocol: ProtocolOpenAIResponses, Model: "vendor-x/model-y", Messages: hi},
			status: 200, body: `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":2,"cost":0.01,"is_byok":true,"cost_details":{"upstream_inference_input_cost":0.25,"upstream_inference_output_cost":0.5}}}`,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				require.NotNil(t, out.UpstreamCostUSD)
				assert.Equal(t, 0.75, *out.UpstreamCostUSD, "the input and output parts are added")
			},
		},
		{
			name: "router messages with thinking and a tool call", sourceType: SourceTypeOpenRouter, vendor: VendorAnthropic,
			req: ProbeRequest{Protocol: ProtocolAnthropic, Model: "vendor-x/model-y", MaxTokens: 1024,
				Messages: []ProbeMessage{{Role: RoleSystem, Content: "Be brief."}, {Role: RoleUser, Content: "Hi"}},
				Params:   ParamsProfile{Thinking: "adaptive", ReasoningEffort: "low", Temperature: &temperature, OmitTemperature: true}, Tools: []ProbeTool{{Name: "get_time"}}},
			status: 200, body: fixtureRouterMessages,
			check: func(t *testing.T, out ProbeResponse, path, _ string, h http.Header, body map[string]any) {
				assert.Equal(t, "/api/v1/messages", path)
				assert.Equal(t, "Bearer "+testAPIKey, h.Get("Authorization"))
				assert.Empty(t, h.Get("X-Api-Key"))
				assert.Equal(t, map[string]any{"model": "vendor-x/model-y", "system": "Be brief.", "max_tokens": float64(1024),
					"messages": []any{map[string]any{"role": "user", "content": "Hi"}},
					"thinking": map[string]any{"type": "adaptive"}, "output_config": map[string]any{"effort": "low"},
					"tools":    []any{map[string]any{"name": "get_time", "input_schema": map[string]any{"type": "object", "properties": map[string]any{}}}},
					"provider": map[string]any{"only": []any{"anthropic"}, "allow_fallbacks": false}}, body)
				assert.Equal(t, "The user wants the current local time in Tokyo. That's a single lookup, so I'll call `get_time` with \"Tokyo.\"", out.Text)
				assert.Equal(t, FinishToolCalls, out.FinishReason)
				assert.Equal(t, "tool_use", out.NativeFinishReason)
				assert.Equal(t, []string{"CAQSxQcKEAgUGAI4AUIIdGhpbmtpbmcSDE31PypaURd+9No8CRoMcX09e0nxmRzu"}, out.Signatures)
				assert.Equal(t, []any{408, 192, 0, 99}, usageValues(out.Usage))
				require.NotNil(t, out.CostUSD)
				assert.Equal(t, 0.0001368, *out.CostUSD)
			},
		},
		{
			name: "router error forwarding the provider's", sourceType: SourceTypeOpenRouter, vendor: VendorGoogle,
			req: ProbeRequest{Protocol: ProtocolOpenAIResponses, Model: "vendor-x/model-y", Messages: hi}, status: 400, body: fixtureRouterProvider400,
			headers: map[string]string{"X-Openrouter-Error-Origin": "provider"},
			check: func(t *testing.T, out ProbeResponse, path, _ string, _ http.Header, _ map[string]any) {
				assert.Equal(t, "/api/v1/responses", path)
				require.NotNil(t, out.Error)
				assert.Equal(t, "400", out.Error.Code)
				assert.Contains(t, out.Error.Raw, `"message": "Invalid thought signature."`)
				assert.Equal(t, "provider", out.Headers["x-openrouter-error-origin"])
			},
		},
		{
			name: "router 200 without a result", sourceType: SourceTypeOpenRouter, vendor: VendorAnthropic,
			req: ProbeRequest{Protocol: ProtocolAnthropic, Model: "vendor-x/model-y", Messages: hi}, status: 200, body: fixtureRouterBlank,
			wantErr: ErrMalformedResponse,
		},
		{
			name: "official messages", sourceType: SourceTypeOfficial, vendor: VendorAnthropic,
			req:    ProbeRequest{Protocol: ProtocolAnthropic, Model: "model-a", Messages: hi, MaxTokens: 4096, Params: ParamsProfile{Thinking: "disabled", Temperature: &temperature}},
			status: 200,
			body: `{"id":"msg_1","type":"message","role":"assistant","model":"model-a","content":[{"type":"thinking","thinking":"Counting.","signature":"sig-one"},` +
				`{"type":"text","text":"46"}],"stop_reason":"end_turn","usage":{"input_tokens":20,"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"output_tokens":30,"output_tokens_details":{"thinking_tokens":25}}}`,
			check: func(t *testing.T, out ProbeResponse, path, _ string, h http.Header, body map[string]any) {
				assert.Equal(t, "/v1/messages", path)
				assert.Equal(t, testAPIKey, h.Get("X-Api-Key"))
				assert.Equal(t, "2023-06-01", h.Get("Anthropic-Version"))
				assert.Empty(t, h.Get("Authorization"))
				assert.Equal(t, 0.7, body["temperature"])
				assert.Equal(t, map[string]any{"type": "disabled"}, body["thinking"])
				assert.NotContains(t, body, "provider")
				assert.Equal(t, "46", out.Text, "thinking text is not answer text")
				assert.Equal(t, FinishStop, out.FinishReason)
				// Cache reads and writes are input tokens.
				assert.Equal(t, []any{125, 30, 100, 25}, usageValues(out.Usage))
				assert.Equal(t, []string{"sig-one"}, out.Signatures)
			},
		},
		{
			name: "official messages rejection", sourceType: SourceTypeOfficial, vendor: VendorAnthropic,
			req: ProbeRequest{Protocol: ProtocolAnthropic, Model: "model-a", Messages: hi}, status: 400,
			body: `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid ` + "`signature`" + ` in ` + "`thinking`" + ` block"}}`,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				require.NotNil(t, out.Error)
				assert.Equal(t, "invalid_request_error", out.Error.Type)
				assert.Equal(t, "messages.1.content.0: Invalid `signature` in `thinking` block", out.Error.Message)
			},
		},
		{
			name: "official generateContent", sourceType: SourceTypeOfficial, vendor: VendorGoogle,
			req: ProbeRequest{Protocol: ProtocolGemini, Model: "models/model-a", MaxTokens: 8192, Params: ParamsProfile{ReasoningEffort: "minimal", Temperature: &temperature},
				Messages: []ProbeMessage{{Role: RoleSystem, Content: "Be brief."}, {Role: RoleUser, Content: "Hi"}, {Role: RoleAssistant, Content: "Hello"}, {Role: RoleUser, Content: "Capital of France?"}},
				Tools:    []ProbeTool{{Name: "get_time", Parameters: map[string]any{"type": "object"}}}},
			status: 200,
			body: `{"candidates":[{"content":{"parts":[{"text":"Thinking it over.","thought":true},{"text":"Paris","thoughtSignature":"sig-g"}]},"finishReason":"STOP"}],` +
				`"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"thoughtsTokenCount":40}}`,
			check: func(t *testing.T, out ProbeResponse, path, _ string, h http.Header, body map[string]any) {
				assert.Equal(t, "/v1beta/models/model-a:generateContent", path)
				assert.Equal(t, testAPIKey, h.Get("X-Goog-Api-Key"))
				assert.Empty(t, h.Get("Authorization"))
				assert.Equal(t, map[string]any{
					"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "Be brief."}}},
					"contents": []any{
						map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Hi"}}},
						map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Hello"}}},
						map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Capital of France?"}}},
					},
					"generationConfig": map[string]any{"maxOutputTokens": float64(8192), "temperature": 0.7, "thinkingConfig": map[string]any{"thinkingLevel": "minimal"}},
					"tools":            []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "get_time", "parameters": map[string]any{"type": "object"}}}}},
				}, body)
				assert.Equal(t, "Paris", out.Text)
				assert.Equal(t, FinishStop, out.FinishReason)
				// Thinking tokens are output tokens; an absent count is zero.
				assert.Equal(t, []any{12, 43, 0, 40}, usageValues(out.Usage))
				assert.Equal(t, []string{"sig-g"}, out.Signatures)
				assert.Equal(t, "candidates,usageMetadata{candidatesTokenCount,promptTokenCount,thoughtsTokenCount}", out.Envelope)
			},
		},
		{
			name: "generateContent blocked prompt", sourceType: SourceTypeOfficial, vendor: VendorGoogle,
			req: ProbeRequest{Protocol: ProtocolGemini, Model: "model-a", Messages: hi}, status: 200,
			body: `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":5}}`,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				assert.Equal(t, FinishContentFilter, out.FinishReason)
				assert.Nil(t, out.Error)
			},
		},
		{
			name: "generateContent rejection", sourceType: SourceTypeOfficial, vendor: VendorGoogle,
			req: ProbeRequest{Protocol: ProtocolGemini, Model: "model-a", Messages: hi}, status: 400,
			body: `{"error":{"code":400,"message":"Corrupted thought signature.","status":"INVALID_ARGUMENT"}}`,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				require.NotNil(t, out.Error)
				assert.Equal(t, [3]string{"INVALID_ARGUMENT", "400", "Corrupted thought signature."}, [3]string{out.Error.Type, out.Error.Code, out.Error.Message})
			},
		},
		{
			name: "2xx error envelope", sourceType: SourceTypeOpenRouter, vendor: VendorOpenAI,
			req: ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "vendor-x/model-y", Messages: hi}, status: 200,
			body: `{"error":{"message":"upstream overloaded","code":502}}`, wantErr: ErrIncompleteResponse,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				require.NotNil(t, out.Error)
				assert.Equal(t, "502", out.Error.Code)
				assert.Equal(t, FinishError, out.FinishReason)
			},
		},
		{
			name: "responses cut at the output limit", sourceType: SourceTypeOfficial, vendor: VendorOpenAI,
			req: ProbeRequest{Protocol: ProtocolOpenAIResponses, Model: "model-a", Messages: hi}, status: 200,
			body: `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"reasoning","summary":[]}],"usage":{"input_tokens":9,"output_tokens":16}}`,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ http.Header, _ map[string]any) {
				assert.Equal(t, FinishLength, out.FinishReason)
				assert.Equal(t, []any{9, 16, nil, nil}, usageValues(out.Usage))
			},
		},
		{
			name: "responses failed", sourceType: SourceTypeOfficial, vendor: VendorOpenAI,
			req: ProbeRequest{Protocol: ProtocolOpenAIResponses, Model: "model-a", Messages: hi}, status: 200,
			body: `{"status":"failed","output":[],"error":{"code":"server_error","message":"failed"}}`, wantErr: ErrIncompleteResponse,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, capture := upstreamStub(t, c.status, "application/json", c.headers, c.body)
			out, err := stubExecutor(t, c.sourceType, c.vendor, srv).Do(context.Background(), c.req)
			if c.wantErr != nil {
				require.ErrorIs(t, err, c.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, c.status, out.Status)
			assert.Positive(t, out.Latency)
			if c.check != nil {
				path, query, header, body := capture.last()
				c.check(t, out, path, query, header, body)
			}
		})
	}

	// A source answers only its own protocols, and only valid model names.
	srv, capture := upstreamStub(t, 200, "application/json", nil, "{}")
	var message *common.Message
	_, err := stubExecutor(t, SourceTypeOpenRouter, VendorGoogle, srv).Do(context.Background(), ProbeRequest{Protocol: ProtocolGemini, Model: "model-a", Messages: hi})
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Protocol {{protocol}} is not available for this source", message.Key)
	_, err = stubExecutor(t, SourceTypeOfficial, VendorGoogle, srv).Do(context.Background(), ProbeRequest{Protocol: ProtocolGemini, Model: "model-a/../x", Messages: hi})
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Model name {{model}} is invalid", message.Key)
	assert.Zero(t, capture.hits, "refused requests are never sent")
}

// sseBody joins events into a text/event-stream body; an event is its
// "event:" and "data:" lines.
func sseBody(events ...string) string {
	return strings.Join(events, "\n\n") + "\n\n"
}

// TestDirectExecutorStreams checks the streamed form of every protocol:
// the answer assembled from the events, signatures only from finished
// blocks, cumulative usage, bounded event copies, and a stream that ends
// before its end marker or with an error event reported as incomplete.
func TestDirectExecutorStreams(t *testing.T) {
	longSignature := strings.Repeat("s", 10_000)
	hi := []ProbeMessage{{Role: RoleUser, Content: "Hi"}}
	chatEvents := []string{
		`data: {"choices":[{"delta":{"role":"assistant","content":""}}]}`,
		`data: {"choices":[{"delta":{"reasoning_details":[{"type":"reasoning.text","signature":"` + longSignature + `"}]}}]}`,
		`data: {"choices":[{"delta":{"content":"Hel"}}]}`,
		`: keep-alive comment`,
		`data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":2,"completion_tokens_details":{"reasoning_tokens":0}}}`,
		`data: [DONE]`,
	}
	anthropicEvents := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":1,\"cache_read_input_tokens\":100}}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Let me count.\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig-part-1\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig-part-2\"}}",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\",\"signature\":\"\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"cut-off\"}}",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"text_delta\",\"text\":\"46\"}}",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":2}",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":42}}",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}",
	}
	cases := []struct {
		name               string
		sourceType, vendor string
		protocol           Protocol
		events             []string
		wantErr            error
		check              func(t *testing.T, out ProbeResponse, path, query string, body map[string]any)
	}{
		{
			name: "chat", sourceType: SourceTypeOfficial, vendor: VendorOpenAI, protocol: ProtocolOpenAIChat, events: chatEvents,
			check: func(t *testing.T, out ProbeResponse, path, _ string, body map[string]any) {
				assert.Equal(t, true, body["stream"])
				assert.Equal(t, map[string]any{"include_usage": true}, body["stream_options"])
				assert.Equal(t, "Hello", out.Text)
				assert.Equal(t, FinishStop, out.FinishReason)
				assert.Equal(t, []any{9, 2, nil, 0}, usageValues(out.Usage))
				assert.Equal(t, []string{longSignature}, out.Signatures, "signatures are kept whole")
				require.Len(t, out.SSEEvents, 6)
				for _, ev := range out.SSEEvents {
					assert.Equal(t, "message", ev.Name)
					assert.LessOrEqual(t, len(ev.Data), MaxSSEEventData)
					if ev.Data != "[DONE]" {
						var v map[string]any
						assert.NoError(t, common.UnmarshalJsonStr(ev.Data, &v), "event copies stay valid JSON: %s", ev.Data)
					}
				}
				assert.Positive(t, out.TTFT)
				assert.Equal(t, "choices,usage{completion_tokens,completion_tokens_details,prompt_tokens}", out.Envelope)
			},
		},
		{
			name: "chat cut before [DONE]", sourceType: SourceTypeOfficial, vendor: VendorOpenAI, protocol: ProtocolOpenAIChat,
			events: chatEvents[:3], wantErr: ErrIncompleteResponse,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ map[string]any) {
				assert.Equal(t, "Hel", out.Text, "what arrived is kept")
			},
		},
		{
			name: "responses", sourceType: SourceTypeOfficial, vendor: VendorOpenAI, protocol: ProtocolOpenAIResponses,
			events: []string{
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\",\"output\":[]}}",
				"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"reasoning\",\"encrypted_content\":\"enc-1\"}}",
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"4\"}",
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"6\"}",
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"reasoning\",\"encrypted_content\":\"enc-1\"},{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"46\"}]}],\"usage\":{\"input_tokens\":20,\"output_tokens\":30,\"output_tokens_details\":{\"reasoning_tokens\":28}}}}",
			},
			check: func(t *testing.T, out ProbeResponse, path, _ string, body map[string]any) {
				assert.Equal(t, "/v1/responses", path)
				assert.Equal(t, true, body["stream"])
				assert.Equal(t, "46", out.Text)
				assert.Equal(t, []string{"enc-1"}, out.Signatures)
				assert.Equal(t, FinishStop, out.FinishReason)
				assert.Equal(t, []any{20, 30, nil, 28}, usageValues(out.Usage))
				assert.Equal(t, "response.output_text.delta", out.SSEEvents[2].Name)
			},
		},
		{
			// The final object is authoritative but never erases a finished
			// reasoning item's signature or a finished function call that it
			// does not repeat.
			name: "responses final object without the item payloads", sourceType: SourceTypeOfficial, vendor: VendorOpenAI, protocol: ProtocolOpenAIResponses,
			events: []string{
				"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"reasoning\",\"id\":\"rs_1\",\"encrypted_content\":\"enc-1\"}}",
				"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"name\":\"get_time\"}}",
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"reasoning\",\"id\":\"rs_1\"}]}}",
			},
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ map[string]any) {
				assert.Equal(t, []string{"enc-1"}, out.Signatures)
				assert.Equal(t, FinishToolCalls, out.FinishReason)
			},
		},
		{
			name: "messages", sourceType: SourceTypeOfficial, vendor: VendorAnthropic, protocol: ProtocolAnthropic, events: anthropicEvents,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ map[string]any) {
				assert.Equal(t, "46", out.Text)
				assert.Equal(t, []string{"sig-part-1sig-part-2"}, out.Signatures, "a thinking block cut off before its end has no signature")
				assert.Equal(t, FinishStop, out.FinishReason)
				assert.Equal(t, []any{120, 42, 100, nil}, usageValues(out.Usage))
			},
		},
		{
			name: "messages error event", sourceType: SourceTypeOfficial, vendor: VendorAnthropic, protocol: ProtocolAnthropic,
			events:  append(slices.Clone(anthropicEvents[:3]), "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}"),
			wantErr: ErrIncompleteResponse,
			check: func(t *testing.T, out ProbeResponse, _, _ string, _ map[string]any) {
				require.NotNil(t, out.Error)
				assert.Equal(t, "overloaded_error", out.Error.Type)
				assert.Empty(t, out.Signatures)
			},
		},
		{
			name: "streamGenerateContent", sourceType: SourceTypeOfficial, vendor: VendorGoogle, protocol: ProtocolGemini,
			events: []string{
				`data: {"candidates":[{"content":{"parts":[{"text":"Thinking.","thought":true}]}}]}`,
				`data: {"candidates":[{"content":{"parts":[{"text":"Par","thoughtSignature":"sig-g"}]}}]}`,
				`data: {"candidates":[{"content":{"parts":[{"text":"is"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":3,"thoughtsTokenCount":40}}`,
			},
			check: func(t *testing.T, out ProbeResponse, path, query string, _ map[string]any) {
				assert.Equal(t, "/v1beta/models/model-a:streamGenerateContent", path)
				assert.Equal(t, "alt=sse", query)
				assert.Equal(t, "Paris", out.Text)
				assert.Equal(t, []string{"sig-g"}, out.Signatures)
				assert.Equal(t, FinishStop, out.FinishReason)
				assert.Equal(t, []any{12, 43, 0, 40}, usageValues(out.Usage))
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, capture := upstreamStub(t, 200, "text/event-stream; charset=utf-8", nil, sseBody(c.events...))
			out, err := stubExecutor(t, c.sourceType, c.vendor, srv).Do(context.Background(),
				ProbeRequest{Protocol: c.protocol, Model: "model-a", Messages: hi, MaxTokens: 64, Stream: true})
			if c.wantErr != nil {
				require.ErrorIs(t, err, c.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, sseBody(c.events...), string(out.Body), "the raw stream is kept")
			path, query, _, body := capture.last()
			c.check(t, out, path, query, body)
		})
	}
}

// TestDirectExecutorSafety checks what keeps a reference source safe to
// call: the 2 MiB read limit, the API key never coming back in anything the
// executor returns, redirects never followed, the context deadline, the
// free counting endpoint and the configuration rules.
func TestDirectExecutorSafety(t *testing.T) {
	hi := []ProbeMessage{{Role: RoleUser, Content: "Hi"}}
	chat := ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi}

	big := `{"choices":[{"message":{"content":"` + strings.Repeat("x", MaxResponseBody) + `"}}]}`
	srv, _ := upstreamStub(t, 200, "application/json", nil, big)
	out, err := stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).Do(context.Background(), chat)
	require.ErrorIs(t, err, ErrResponseTooLarge)
	assert.True(t, out.Truncated)
	assert.Len(t, out.Body, MaxResponseBody)

	echo := `{"error":{"message":"Incorrect API key provided: ` + testAPIKey + `","type":"invalid_request_error","code":"invalid_api_key"}}`
	srv, _ = upstreamStub(t, 401, "application/json", map[string]string{"X-Request-Id": "req-" + testAPIKey}, echo)
	out, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).Do(context.Background(), chat)
	require.NoError(t, err)
	require.NotNil(t, out.Error)
	assert.Equal(t, "Incorrect API key provided: ***", out.Error.Message)
	assert.Equal(t, "req-***", out.Headers["x-request-id"])
	assert.NotContains(t, string(out.Body), testAPIKey)
	srv, _ = upstreamStub(t, 200, "application/json", nil, `{"choices":[{"message":{"content":"your key is `+testAPIKey+`"},"finish_reason":"stop"}]}`)
	out, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).Do(context.Background(), chat)
	require.NoError(t, err)
	assert.Equal(t, "your key is ***", out.Text)
	_, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).Do(context.Background(),
		ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model " + testAPIKey, Messages: hi})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testAPIKey)
	var refusal *common.Message
	require.ErrorAs(t, err, &refusal, "a refusal keeps its type through redaction")
	assert.Equal(t, "Model name {{model}} is invalid", refusal.Key)
	assert.Equal(t, map[string]any{"model": "model ***"}, refusal.Params)
	cfg := DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: testAPIKey}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.NotContains(t, fmt.Sprintf(verb, cfg), testAPIKey, verb)
	}

	target, targetCapture := upstreamStub(t, 200, "application/json", nil, fixtureOpenAIChat)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	out, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, redirect).Do(context.Background(), chat)
	require.NoError(t, err)
	assert.Equal(t, http.StatusFound, out.Status)
	assert.Zero(t, targetCapture.hits, "the credentials never reach the redirect target")

	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reading the body lets the server notice the client hanging up.
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(hang.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	out, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, hang).Do(ctx, chat)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, out.RequestSent, "the upstream received the request and may bill it")

	// A connection dropped after the request was written may still have
	// generated an answer; a request that could not connect never left.
	dropped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(dropped.Close)
	out, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, dropped).Do(context.Background(), chat)
	require.Error(t, err)
	assert.Equal(t, [2]any{0, true}, [2]any{out.Status, out.RequestSent})
	closed := httptest.NewServer(http.NotFoundHandler())
	unreachable := stubExecutor(t, SourceTypeOfficial, VendorOpenAI, closed)
	closed.Close()
	out, err = unreachable.Do(context.Background(), chat)
	require.Error(t, err)
	assert.False(t, out.RequestSent)

	// Upstream error text is cleaned of invalid UTF-8 and NUL bytes, which
	// MySQL and PostgreSQL refuse to store in the run's error.
	srv, _ = upstreamStub(t, 403, "text/plain", nil, "caf\xe9\x00!")
	out, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).Do(context.Background(), chat)
	require.NoError(t, err)
	require.NotNil(t, out.Error)
	assert.Equal(t, "caf\uFFFD!", out.Error.Message)

	// The production client has no fixed timeout, so a request whose context
	// has no deadline gets DefaultProbeTimeout; a caller's deadline is kept.
	recorder := &deadlineRecorder{}
	recorded, err := NewDirectExecutor(DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: testAPIKey}, &http.Client{Transport: recorder})
	require.NoError(t, err)
	before := time.Now()
	_, err = recorded.Do(context.Background(), chat)
	require.NoError(t, err)
	_, _ = recorded.CountInputTokens(context.Background(), chat)
	after := time.Now()
	callerCtx, callerCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer callerCancel()
	_, err = recorded.Do(callerCtx, chat)
	require.NoError(t, err)
	require.Len(t, recorder.deadlines, 3)
	for _, deadline := range recorder.deadlines[:2] {
		assert.WithinRange(t, deadline, before.Add(DefaultProbeTimeout), after.Add(DefaultProbeTimeout))
	}
	callerDeadline, _ := callerCtx.Deadline()
	assert.Equal(t, callerDeadline, recorder.deadlines[2])

	// The free counting endpoint takes only what changes the count.
	srv, capture := upstreamStub(t, 200, "application/json", nil, fixtureOpenAICount)
	counter := stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv)
	n, err := counter.CountInputTokens(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIResponses, Model: "model-a", Messages: hi,
		MaxTokens: 64, Params: ParamsProfile{ReasoningEffort: "low"}, Include: []string{"reasoning.encrypted_content"}})
	require.NoError(t, err)
	assert.Equal(t, 16, n)
	path, _, _, body := capture.last()
	assert.Equal(t, "/v1/responses/input_tokens", path)
	assert.Equal(t, map[string]any{"model": "model-a", "input": []any{map[string]any{"role": "user", "content": "Hi"}}, "reasoning": map[string]any{"effort": "low"}}, body)
	srv, _ = upstreamStub(t, 400, "application/json", nil, fixtureOpenAICount400)
	_, err = stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).CountInputTokens(context.Background(), chat)
	var upstream *UpstreamError
	require.ErrorAs(t, err, &upstream)
	assert.Equal(t, [2]any{400, "invalid_encrypted_content"}, [2]any{upstream.Status, upstream.Code})
	srv, capture = upstreamStub(t, 200, "application/json", nil, fixtureOpenAICount)
	_, err = stubExecutor(t, SourceTypeOpenRouter, VendorOpenAI, srv).CountInputTokens(context.Background(), chat)
	assert.ErrorIs(t, err, ErrCountUnsupported)
	assert.Zero(t, capture.hits)

	configs := []struct {
		cfg DirectConfig
		key string
	}{
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: testAPIKey}, ""},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorAnthropic, BaseURL: "https://API.anthropic.com:443/", APIKey: testAPIKey}, ""},
		{DirectConfig{SourceType: SourceTypeOpenRouter, Vendor: VendorGoogle, BaseURL: "https://openrouter.ai", APIKey: testAPIKey, ProviderOnly: []string{"google-ai-studio"}}, ""},
		{DirectConfig{SourceType: "proxy", Vendor: VendorOpenAI, APIKey: testAPIKey}, "Source type must be official or openrouter"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: "other", APIKey: testAPIKey}, "Vendor must be openai, anthropic or google"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, BaseURL: "http://api.openai.com", APIKey: testAPIKey}, "Base URL must be an https origin such as {{example}}, without credentials, path, query or fragment"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, BaseURL: "https://api.openai.com/v1", APIKey: testAPIKey}, "Base URL must be an https origin such as {{example}}, without credentials, path, query or fragment"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, BaseURL: "https://user:pw@api.openai.com", APIKey: testAPIKey}, "Base URL must be an https origin such as {{example}}, without credentials, path, query or fragment"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, BaseURL: "https://api.openai.com:8443", APIKey: testAPIKey}, "Base URL host must be {{host}} for this source"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, BaseURL: "https://openrouter.ai", APIKey: testAPIKey}, "Base URL host must be {{host}} for this source"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI}, "API key is required"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: "short"}, "API key format is invalid"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: "sk-with a space"}, "API key format is invalid"},
		{DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: testAPIKey, ProviderOnly: []string{"openai"}}, "Provider pinning applies only to OpenRouter sources"},
		{DirectConfig{SourceType: SourceTypeOpenRouter, Vendor: VendorOpenAI, APIKey: testAPIKey}, "OpenRouter sources must pin the provider to {{provider}}"},
		{DirectConfig{SourceType: SourceTypeOpenRouter, Vendor: VendorAnthropic, APIKey: testAPIKey, ProviderOnly: []string{"anthropic", "other"}}, "OpenRouter sources must pin the provider to {{provider}}"},
	}
	for _, c := range configs {
		err := ValidateDirectConfig(c.cfg)
		if c.key == "" {
			assert.NoError(t, err, "%+v", c.cfg)
			continue
		}
		var message *common.Message
		require.ErrorAs(t, err, &message, "%+v", c.cfg)
		assert.Equal(t, c.key, message.Key, "%+v", c.cfg)
		assert.NotContains(t, err.Error(), testAPIKey)
	}
	_, err = NewDirectExecutor(configs[0].cfg, nil)
	assert.Error(t, err, "an HTTP client is required")
}

// deadlineRecorder is an HTTP transport that records the deadline of every
// request's context and answers with a fixed chat completion.
type deadlineRecorder struct {
	deadlines []time.Time
}

func (d *deadlineRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	deadline, _ := r.Context().Deadline()
	d.deadlines = append(d.deadlines, deadline)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(fixtureOpenAIChat)), Request: r}, nil
}

// testDataKey seals the bank and the registration state in these tests.
var testDataKey = strings.Repeat("ab", 32)

// fpTestTables are every fingerprint table, in the order of model/main.go.
func fpTestTables() []any {
	return []any{
		&model.FpMethodVersion{}, &model.FpReference{}, &model.FpBaseline{}, &model.FpProbeBatch{},
		&model.FpRun{}, &model.FpProbeResult{}, &model.FpPassiveStat{}, &model.FpModelStatus{},
		&model.FpIncident{}, &model.FpEvalResult{}, &model.FpSentinel{}, &model.FpLogEntry{},
		&model.FpLogHash{}, &model.FpCheckpoint{}, &model.FpAnchor{}, &model.FpRunner{},
		&model.FpLogState{}, &model.FpAuditAccount{}, &model.FpPassiveAlarm{}, &model.FpTokenFraming{},
		&model.FpAuditTarget{}, &model.FpRunRequest{}, &model.FpBudgetDay{}, &model.FpAdminNotice{},
	}
}

// useTestDatabase points model.DB at a fresh database holding the
// fingerprint tables, channels, users and tokens, sets the main database
// type the model layer branches on (both restored after the test), and sets
// the data key.
//
// By default (or with FP_TEST_DB=sqlite) the database is an in-memory
// SQLite one. FP_TEST_DB=mysql or FP_TEST_DB=postgres runs the test on
// MySQL or PostgreSQL instead, on the loopback server that TEST_MYSQL_DSN
// or TEST_POSTGRES_DSN names:
//
//	FP_TEST_DB=mysql TEST_MYSQL_DSN='root@tcp(127.0.0.1:3306)/mysql?parseTime=true&charset=utf8mb4' go test ./service/fingerprint/
//	FP_TEST_DB=postgres TEST_POSTGRES_DSN='postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable' go test ./service/fingerprint/
//
// See openServerTestDatabase for what is created and removed there.
func useTestDatabase(t *testing.T) {
	t.Helper()
	db, kind := openTestDatabase(t, "")
	require.NoError(t, db.AutoMigrate(append(fpTestTables(), &model.Channel{}, &model.User{}, &model.Token{})...))
	previousDB, previousType := model.DB, common.MainDatabaseType()
	model.DB = db
	common.SetMainDatabaseType(kind)
	t.Cleanup(func() {
		model.DB = previousDB
		common.SetMainDatabaseType(previousType)
	})
	t.Setenv(DataKeyEnv, testDataKey)
}

// openTestDatabase opens an empty database of the FP_TEST_DB kind (see
// useTestDatabase), closed and removed after the test. label tells apart
// the SQLite databases of one test.
func openTestDatabase(t *testing.T, label string) (*gorm.DB, common.DatabaseType) {
	t.Helper()
	kind := common.DatabaseType(os.Getenv("FP_TEST_DB"))
	var db *gorm.DB
	switch kind {
	case "", common.DatabaseTypeSQLite:
		kind = common.DatabaseTypeSQLite
		name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + label
		var err error
		db, err = gorm.Open(sqlite.Open("file:"+name+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		// One connection: an in-memory database lives as long as it, and
		// SQLite allows one writer anyway.
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
	case common.DatabaseTypeMySQL, common.DatabaseTypePostgreSQL:
		db = openServerTestDatabase(t, kind)
	default:
		t.Fatalf("FP_TEST_DB must be empty, %q, %q or %q, not %q", common.DatabaseTypeSQLite, common.DatabaseTypeMySQL, common.DatabaseTypePostgreSQL, kind)
	}
	return db, kind
}

// openServerTestDatabase creates a database of its own for the test on the
// MySQL or PostgreSQL server that TEST_MYSQL_DSN or TEST_POSTGRES_DSN names,
// and opens it with the driver settings of model.InitDB. Only a server at a
// loopback IP address is accepted. The database the DSN names is used only
// to create and drop the new one; it is never written or dropped itself.
// Each call creates a new database, so a test that calls openTestDatabase
// twice gets two. A new database is dropped after a test that passes and
// kept, under the logged name, after one that fails.
func openServerTestDatabase(t *testing.T, kind common.DatabaseType) *gorm.DB {
	t.Helper()
	envName := "TEST_POSTGRES_DSN"
	if kind == common.DatabaseTypeMySQL {
		envName = "TEST_MYSQL_DSN"
	}
	dsn := strings.TrimSpace(os.Getenv(envName))
	require.NotEmpty(t, dsn, "FP_TEST_DB=%s needs %s", kind, envName)
	name := fmt.Sprintf("fp_test_%d", time.Now().UnixNano())
	var admin, isolated gorm.Dialector
	createSQL := "CREATE DATABASE " + name
	if kind == common.DatabaseTypeMySQL {
		config, err := sqlmysql.ParseDSN(dsn)
		require.NoError(t, err)
		require.Equal(t, "tcp", config.Net, "database tests only permit loopback TCP servers")
		host, _, err := net.SplitHostPort(config.Addr)
		require.NoError(t, err)
		ip := net.ParseIP(host)
		require.True(t, ip != nil && ip.IsLoopback(), "database tests only permit loopback servers, not %s", host)
		// model.InitDB opens MySQL with parseTime and prepared statements.
		config.ParseTime = true
		admin = mysql.Open(config.FormatDSN())
		config.DBName = name
		isolated = mysql.Open(config.FormatDSN())
		// No IF NOT EXISTS: a name collision fails before any data is written.
		createSQL += " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"
	} else {
		parsed, err := url.Parse(dsn)
		require.NoError(t, err)
		ip := net.ParseIP(parsed.Hostname())
		require.True(t, ip != nil && ip.IsLoopback(), "database tests only permit loopback servers, not %s", parsed.Hostname())
		// pgx dials the hosts of its parsed config, which a host query
		// parameter or a service file can change, so check those as well.
		pgConfig, err := pgconn.ParseConfig(dsn)
		require.NoError(t, err)
		hosts := []string{pgConfig.Host}
		for _, fallback := range pgConfig.Fallbacks {
			hosts = append(hosts, fallback.Host)
		}
		for _, host := range hosts {
			ip := net.ParseIP(host)
			require.True(t, ip != nil && ip.IsLoopback(), "database tests only permit loopback servers, not %s", host)
		}
		admin = postgres.Open(dsn)
		parsed.Path = "/" + name
		// model.InitDB opens PostgreSQL with the simple protocol and without
		// prepared statements.
		isolated = postgres.New(postgres.Config{DSN: parsed.String(), PreferSimpleProtocol: true})
	}
	silent := logger.Default.LogMode(logger.Silent)
	adminDB, err := gorm.Open(admin, &gorm.Config{Logger: silent})
	require.NoError(t, err)
	adminSQL, err := adminDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = adminSQL.Close() })
	require.NoError(t, adminDB.Exec(createSQL).Error)
	t.Logf("isolated %s database: %s", kind, name)

	db, err := gorm.Open(isolated, &gorm.Config{Logger: silent, PrepareStmt: kind == common.DatabaseTypeMySQL})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	// Cleanups run last in, first out: the connections are closed before the
	// database is dropped.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept isolated %s database %s for inspection", kind, name)
			return
		}
		assert.NoError(t, adminDB.Exec("DROP DATABASE "+name).Error)
	})
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// kbfTestItems are n valid KBF bank items of the chromosome-count domain.
func kbfTestItems(t *testing.T, n int) []KBFBankItem {
	d := mustDomain(t, "chromosome_2n")
	items := make([]KBFBankItem, n)
	for i := range items {
		ref := float64(2 * (i + 10))
		items[i] = NewKBFBankItem(d, probe.KBFItem{ID: NewProbeItemID(), Subject: fmt.Sprintf("Species number %d", i), Ref: ref, RefText: strconv.Itoa(int(ref))})
	}
	return items
}

// TestProbeBank checks sealed batches: the Merkle root is the RFC 6962 root
// over the documented leaves (so a revealed batch can be checked by anyone),
// the content is sealed, a stored batch opens only while it matches its
// root and its record, and the lifecycle and selection rules.
func TestProbeBank(t *testing.T) {
	useTestDatabase(t)
	items := kbfTestItems(t, 5)
	row, content, err := BuildBatch("model-a", "v1", items)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(row.BatchId, LayerKBF+"_") && len(row.BatchId) <= 32, row.BatchId)
	assert.Equal(t, [3]string{LayerKBF, "model-a", model.FpBatchStatusDraft}, [3]string{row.Layer, row.ModelKey, row.Status})
	assert.Equal(t, 5, row.ItemCount)
	assert.Equal(t, [2]int64{model.FpLogIndexNone, model.FpLogIndexNone}, [2]int64{row.CommitLogIndex, row.RevealLogIndex})
	assert.True(t, row.ContentEncrypted)
	assert.True(t, strings.HasPrefix(string(row.Content), "fpenc:v1:"))
	assert.NotContains(t, string(row.Content), "Species number")
	assert.Len(t, content.Nonce, 64)

	// Leaf i is the canonical JSON of {"batch_id","item","nonce"}.
	leaves := make([][]byte, len(items))
	for i, item := range items {
		canonicalItem, err := CanonicalJSON(item)
		require.NoError(t, err)
		leaves[i] = []byte(`{"batch_id":"` + row.BatchId + `","item":` + string(canonicalItem) + `,"nonce":"` + content.Nonce + `"}`)
	}
	root := MerkleRoot(leaves)
	assert.Equal(t, hex.EncodeToString(root[:]), row.MerkleRoot)
	require.NoError(t, VerifyBatchRoot(content, strings.ToUpper(row.MerkleRoot)))

	require.NoError(t, model.CreateFpProbeBatch(model.DB, row))
	stored, err := model.GetFpProbeBatchByBatchID(row.BatchId)
	require.NoError(t, err)
	opened, err := OpenBatch(stored)
	require.NoError(t, err)
	got, err := opened.KBFItems()
	require.NoError(t, err)
	assert.Equal(t, items, got)
	parsed := probe.ParseNumericAnswer("46.5", got[0].AnswerDomain())
	assert.Equal(t, probe.ReasonNotInteger, parsed.Reason, "answers are parsed with the committed rules")
	_, err = opened.FCQuestions()
	assert.Error(t, err)

	var message *common.Message
	tampered := *stored
	plain, err := Open(string(stored.Content))
	require.NoError(t, err)
	sealed, err := Seal(bytes.Replace(plain, []byte(`"ref":20`), []byte(`"ref":22`), 1))
	require.NoError(t, err)
	tampered.Content = model.LongText(sealed)
	_, err = OpenBatch(&tampered)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Probe batch {{batch_id}} does not match its Merkle root", message.Key)
	tampered = *stored
	tampered.ItemCount = 4
	_, err = OpenBatch(&tampered)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Probe batch {{batch_id}} content does not match its record", message.Key)
	t.Setenv(DataKeyEnv, strings.Repeat("cd", 32))
	_, err = OpenBatch(stored)
	assert.ErrorIs(t, err, ErrSealedDataUnreadable, "a batch sealed with another key cannot be read")
	t.Setenv(DataKeyEnv, testDataKey)

	questions := []probe.FCQuestion{{ID: NewProbeItemID(), Prompt: "Pick a weekday. One word only.", Categories: []string{"monday", "friday"}, Separate: 1}}
	fcRow, _, err := BuildBatch("model-a", "v1", questions)
	require.NoError(t, err)
	assert.Equal(t, LayerFC, fcRow.Layer)
	fcContent, err := OpenBatch(fcRow)
	require.NoError(t, err)
	gotQuestions, err := fcContent.FCQuestions()
	require.NoError(t, err)
	assert.Equal(t, questions, gotQuestions)

	// LINEUP sessions (dr §14.1): 3 to 6 turns, each user message at most
	// 600 runes, each reply but the last (empty) at most 2,400, and no
	// sensitive term.
	sessions := lineupTestSessions(2)
	lineupRow, _, err := BuildBatch("model-a", "v1", sessions)
	require.NoError(t, err)
	assert.Equal(t, [2]any{LayerLineup, 2}, [2]any{lineupRow.Layer, lineupRow.ItemCount})
	lineupContent, err := OpenBatch(lineupRow)
	require.NoError(t, err)
	gotSessions, err := lineupContent.LineupSessions()
	require.NoError(t, err)
	assert.Equal(t, sessions, gotSessions)
	_, err = fcContent.LineupSessions()
	assert.Error(t, err, "an FC batch holds no sessions")
	messages, err := LineupMessages(sessions[0], 2)
	require.NoError(t, err)
	assert.Equal(t, []ProbeMessage{{Role: RoleUser, Content: sessions[0].Turns[0].User}, {Role: RoleAssistant, Content: sessions[0].Turns[0].Assistant},
		{Role: RoleUser, Content: sessions[0].Turns[1].User}}, messages)
	for name, c := range map[string]struct {
		mutate func(s *LineupSession)
		valid  bool
	}{
		"six turns": {func(s *LineupSession) {
			s.Turns = append(s.Turns[:3:3], LineupTurn{User: "And then?", Assistant: "Then water it."}, LineupTurn{User: "Next?", Assistant: "Wait a week."}, LineupTurn{User: "Done?"})
		}, true},
		"600 runes":           {func(s *LineupSession) { s.Turns[0].User = strings.Repeat("é", 600) }, true},
		"no topic":            {func(s *LineupSession) { s.Topic = "" }, true},
		"two turns":           {func(s *LineupSession) { s.Turns = []LineupTurn{s.Turns[0], {User: "Next?"}} }, false},
		"seven turns":         {func(s *LineupSession) { s.Turns = append(slices.Repeat(s.Turns[:1], 6), LineupTurn{User: "Next?"}) }, false},
		"no id":               {func(s *LineupSession) { s.ID = "" }, false},
		"long id":             {func(s *LineupSession) { s.ID = strings.Repeat("a", 65) }, false},
		"blank user":          {func(s *LineupSession) { s.Turns[1].User = "  " }, false},
		"601 runes":           {func(s *LineupSession) { s.Turns[0].User = strings.Repeat("é", 601) }, false},
		"long reply":          {func(s *LineupSession) { s.Turns[0].Assistant = strings.Repeat("a", 2401) }, false},
		"empty earlier reply": {func(s *LineupSession) { s.Turns[1].Assistant = "" }, false},
		"answered last turn":  {func(s *LineupSession) { s.Turns[3].Assistant = "Done." }, false},
		"sensitive user":      {func(s *LineupSession) { s.Turns[2].User = "Plan the attack on the shed." }, false},
		"sensitive reply":     {func(s *LineupSession) { s.Turns[0].Assistant = "Keep the prison garden dry." }, false},
		"sensitive topic":     {func(s *LineupSession) { s.Topic = "Death in the garden" }, false},
		"invalid UTF-8":       {func(s *LineupSession) { s.Turns[0].User = "Plant \xff here" }, false},
	} {
		session := lineupTestSessions(1)[0]
		c.mutate(&session)
		_, _, err := BuildBatch("model-a", "v1", []LineupSession{session})
		if c.valid {
			assert.NoError(t, err, name)
			continue
		}
		assert.Error(t, err, name)
		if name == "invalid UTF-8" {
			continue // JSON cannot carry it
		}
		// A stored batch whose session breaks the rules does not open as
		// sessions either.
		content := BatchContent{BatchID: "lineup_x", Layer: LayerLineup, Items: []common.RawMessage{common.RawMessage(testJSON(t, session))}}
		_, err = content.LineupSessions()
		assert.Error(t, err, name)
	}

	outOfRange := kbfTestItems(t, 1)
	outOfRange[0].Ref = 2000
	invalid := map[string]error{
		"no items":                 batchError(BuildBatch[KBFBankItem]("model-a", "v1", nil)),
		"no method version":        batchError(BuildBatch("model-a", "", items)),
		"duplicate item id":        batchError(BuildBatch("model-a", "v1", []KBFBankItem{items[0], items[0]})),
		"reference out of range":   batchError(BuildBatch("model-a", "v1", outOfRange)),
		"category not normalized":  batchError(BuildBatch("model-a", "v1", []probe.FCQuestion{{ID: "q", Prompt: "p", Categories: []string{"Monday"}, Separate: 1}})),
		"category other":           batchError(BuildBatch("model-a", "v1", []probe.FCQuestion{{ID: "q", Prompt: "p", Categories: []string{probe.FCOther}, Separate: 1}})),
		"duplicate category":       batchError(BuildBatch("model-a", "v1", []probe.FCQuestion{{ID: "q", Prompt: "p", Categories: []string{"red", "red"}, Separate: 1}})),
		"no separate column":       batchError(BuildBatch("model-a", "v1", []probe.FCQuestion{{ID: "q", Prompt: "p", Categories: []string{"red"}}})),
		"layout beyond categories": batchError(BuildBatch("model-a", "v1", []probe.FCQuestion{{ID: "q", Prompt: "p", Categories: []string{"red"}, Separate: 2}})),
	}
	for name, err := range invalid {
		assert.Error(t, err, name)
	}

	transitions := map[[2]string]bool{
		{model.FpBatchStatusDraft, model.FpBatchStatusCommitted}:  true,
		{model.FpBatchStatusCommitted, model.FpBatchStatusActive}: true,
		{model.FpBatchStatusActive, model.FpBatchStatusRetired}:   true,
		{model.FpBatchStatusRetired, model.FpBatchStatusRevealed}: true,
		{model.FpBatchStatusDraft, model.FpBatchStatusActive}:     false,
		{model.FpBatchStatusRevealed, model.FpBatchStatusActive}:  false,
		{model.FpBatchStatusActive, model.FpBatchStatusCommitted}: false,
	}
	for step, want := range transitions {
		assert.Equal(t, want, CanTransition(step[0], step[1]), "%v", step)
	}

	const day = 24 * 60 * 60
	now := int64(100 * day)
	candidates := []model.FpProbeBatch{
		{BatchId: "kbf_c", Status: model.FpBatchStatusActive, Uses: 3, ActivatedAt: now - day},
		{BatchId: "kbf_a", Status: model.FpBatchStatusActive, Uses: 19, ActivatedAt: now - 29*day},
		{BatchId: "kbf_used_up", Status: model.FpBatchStatusActive, Uses: 20, ActivatedAt: now - day},
		{BatchId: "kbf_too_old", Status: model.FpBatchStatusActive, ActivatedAt: now - 30*day},
		{BatchId: "kbf_retired", Status: model.FpBatchStatusRetired, ActivatedAt: now - day},
		{BatchId: "kbf_excluded", Status: model.FpBatchStatusActive, ActivatedAt: now - day},
		{BatchId: "kbf_b", Status: model.FpBatchStatusActive, ActivatedAt: now - day},
		// The limits a batch was committed under win over the arguments.
		{BatchId: "kbf_committed_used_up", Status: model.FpBatchStatusActive, Uses: 5, MaxUses: 5, ActivatedAt: now - day},
		{BatchId: "kbf_d", Status: model.FpBatchStatusActive, Uses: 25, MaxUses: 30, MaxDays: 60, ActivatedAt: now - 40*day},
	}
	exclude := map[string]bool{"kbf_excluded": true}
	picked := map[string]bool{}
	for seed := range uint64(40) {
		b, ok := SelectBatch(candidates, 20, 30, exclude, now, stats.NewSeededRand(seed))
		require.True(t, ok)
		picked[b.BatchId] = true
		reversed := slices.Clone(candidates)
		slices.Reverse(reversed)
		again, _ := SelectBatch(reversed, 20, 30, exclude, now, stats.NewSeededRand(seed))
		assert.Equal(t, b.BatchId, again.BatchId, "the pick does not depend on the candidates' order")
	}
	assert.Equal(t, map[string]bool{"kbf_a": true, "kbf_b": true, "kbf_c": true, "kbf_d": true}, picked)
	_, ok := SelectBatch(candidates[2:6], 20, 30, exclude, now, stats.NewSeededRand(1))
	assert.False(t, ok)

	assert.Equal(t, [][]int{{0, 1, 2}, {3, 4, 5}}, PartitionBatchItems([]int{0, 1, 2, 3, 4, 5, 6}, 3, 0), "a last batch below half size is dropped")
	assert.Equal(t, [][]int{{0, 1, 2}, {3, 4, 5}, {6, 7}}, PartitionBatchItems([]int{0, 1, 2, 3, 4, 5, 6, 7}, 3, 2))
	assert.Equal(t, [][]int{{0, 1, 2}, {3, 4, 5}}, PartitionBatchItems([]int{0, 1, 2, 3, 4, 5, 6, 7}, 3, 3),
		"a last batch below the smallest testable size is dropped")
	assert.Nil(t, PartitionBatchItems([]int{1}, 0, 0))
	id := NewProbeItemID()
	assert.Len(t, id, 16)
	assert.NotEqual(t, id, NewProbeItemID())
}

// batchError returns the error of a BuildBatch call.
func batchError(_ *model.FpProbeBatch, _ BatchContent, err error) error { return err }

// TestMethodVersions checks the pre-registered method records of spec
// §12.3: a definition is stored as canonical JSON under its SHA-256, the
// same definition never makes a new version, a changed one does and
// supersedes the old, and a stored definition that no longer matches its
// hash is refused.
func TestMethodVersions(t *testing.T) {
	useTestDatabase(t)
	s := operation_setting.GetFingerprintSetting()
	def := CurrentMethodDefinition(s)
	assert.Empty(t, def.Version)
	assert.Equal(t, s.AlphaAudit, def.Thresholds.AlphaAudit)
	assert.Equal(t, "binomial_upper_tail_cp99", def.Tests[LayerKBF])
	assert.Equal(t, "pearson_x2_collapsed_top_common_rare_other_permutation_B4999_minp_fisher_cauchy_bonferroni2", def.Tests[LayerFC])
	assert.Equal(t, "per_answer_disagreement_rate_item_block_bootstrap", def.Tests["mix"])
	assert.Equal(t, [4]int{100, 300, 2, 10}, [4]int{def.Suite.FC.DerivationSamples, def.Suite.FC.ReferenceSamples, def.Suite.FC.CategoryMinCount, def.Suite.Calibration.StickyRunLength})
	assert.Equal(t, "cauchy_truncated_hi0.99", def.Tests["combine"])
	assert.Equal(t, [3]any{4999, 5, 0.99}, [3]any{def.Thresholds.FCPermutations, def.Thresholds.FCMinAuditAnswers, def.Thresholds.CauchyUpperClip})
	// The record pins how every FC permutation p-value is drawn, so a
	// verifier can recompute it and a change makes a new version.
	for _, part := range []string{judge.FCPermutationDomain, "0x9e3779b97f4a7c15", "Rand.IntN", "Fisher-Yates", "1e-12"} {
		assert.Contains(t, def.Suite.FC.PermutationStream, part)
	}
	// It also states how the questions are combined and the independence
	// that combination rests on.
	for _, part := range []string{"min(1, 2 * min(p_F, p_C))", "not noted single_column", "p_fc = 1 when m = 0", "Bonferroni", "Fisher's method", "truncated Cauchy", "[cauchy_clip, cauchy_upper_clip]", "fresh single-turn request"} {
		assert.Contains(t, def.Suite.FC.Combination, part)
	}
	// And which questions count as tested: a single-column table counts
	// toward fc_min_questions at p_j = 1 but is left out of the
	// combination, so the rule is part of the suite hash.
	for _, part := range []string{"fc_min_audit_answers", "reference row is empty", "fewer than two non-empty columns", "p_j = 1", "single_column", "counts toward fc_min_questions but is left out of the combination", "column totals"} {
		assert.Contains(t, def.Suite.FC.Untested, part)
	}
	assert.Equal(t, probe.TemplateVersion, def.Suite.TemplateVersion)
	assert.Equal(t, 24, def.Suite.FC.MaxAnswerRunes)
	assert.Equal(t, "{QUESTION} Answer with the number only.", def.Suite.KBF.SingleTemplate)
	assert.Equal(t, s.KBFBatchSize, def.Suite.KBF.BatchSize)
	// The suite carries the 12 public L1 strings of spec §7.2, whose "\n"
	// and "\t" are real newline and tab characters.
	require.Len(t, def.Suite.L1.Strings, 12)
	code, ok := probe.L1StringByID("tok_code")
	require.True(t, ok)
	assert.Equal(t, "def f(x):\n    return [i**2 for i in range(x) if i % 3 == 0]\n", code.Text)
	space, ok := probe.L1StringByID("tok_space")
	require.True(t, ok)
	assert.Equal(t, "    \t\t  \n\n\n   ", space.Text)
	_, ok = probe.L1StringByID("tok_missing")
	assert.False(t, ok)

	// Phase 2: the method carries the audit and passive suites, whose values
	// no setting changes; they are published and hashed with the method, so
	// each is pinned here. Every end-to-end layer starts in its non-hard mode
	// with no evidence basis, which the tests state as well, and no
	// evaluation criterion is registered yet (pending operator decision 3).
	require.NotNil(t, def.Suite.Audit)
	require.NotNil(t, def.Suite.Passive)
	wantAudit := AuditSuite{
		Version:   "audit-v1",
		Rendering: "bare_v2",
		UsageRule: "relayed_zero_usage_missing_any_protocol_v2",
		Schedule: AuditSchedule{
			Process:          "poisson_conditional_uniform",
			L1Placement:      [3][2]float64{{0, 0.1}, {0.45, 0.55}, {0.9, 1}},
			KBFMinGapSeconds: 900,
			LineupPlacement:  [2]float64{0.05, 0.95},
			L0Placement:      [2]float64{0.2, 0.8},
			MaxAttempts:      3,
			StreamShare:      0.5,
		},
		L1: AuditL1Rule{Evidence: "flag_only", EvidenceBasis: []string{}, StringsPerRound: 6,
			ExcludeOnE2E: []string{"tok_space", "tok_code"}, RequireFinish: []string{"stop"}},
		KBF: AuditKBFRule{RoundAssignment: "planned_due_order"},
		FC:  AuditFCRule{EmptyAnswer: "invalid"},
		Lineup: AuditLineupRule{Evidence: "advisory", EvidenceBasis: []string{}, SpareTurns: 1, WindowSeconds: 300,
			TurnChoice: "uniform_2_to_n", Validity: "audited and all references AnswerText-valid; first k valid turns in planned order", UStream: "lineup-u-v1"},
		L0: AuditL0Rule{Evidence: "flag_only", EvidenceBasis: []string{}, Vendors: []string{"openai"},
			EffortLadder: []string{"low", "medium", "high"}, SourceTypes: []string{"official"}},
		Purity: AuditPurityRule{MinAnswers: 20, UsageMissingRate: 0.5, RequestErrorRate: 0.2, ReasoningRefMinRate: 0.5,
			OutputTolTokens: 3, OutputMismatchRate: 0.2, CacheSuspectMin: 3, CacheSuspectMaxPrompt: 1024},
		Attribution: AuditAttribution{Method: "fc_multinomial_laplace_softmax_registration_library", Alpha: 1},
		MixG1:       "attributed_else_envelope",
		Monitor:     "reset_after_conclusive_alarm_confirm",
		BH:          "utc_day_by_finish;provisional_at_finish;final_after_day_end",
		Triggers:    AuditTriggers{ConfirmDelayMinutes: [2]int{5, 55}, ConfirmMaxPerReview: 3, LayerFlagCooldownHours: 24},
		Drift:       AuditDriftRule{KBFPasses: 1, FCFraction: 0.25, L1Recount: true},
		ChannelDiag: AuditChannelDiagRule{L1Rounds: 1, KBFRounds: 1, FCSamples: 10},
		Fillers:     "none",
		ResultsHash: ResultsDigestSchemeV1,
	}
	// The validity and seed rules are texts; their parts are checked below.
	wantAudit.Validity, wantAudit.Seed = def.Suite.Audit.Validity, def.Suite.Audit.Seed
	assert.Equal(t, wantAudit, *def.Suite.Audit)
	ttftEdges := []float64{50, 71, 100, 141, 200, 283, 400, 566, 800, 1131, 1600, 2263, 3200, 4525, 6400, 9051, 12800, 18102, 25600, 36204, 51200, 72408, 102400, 144815, 204800}
	assert.Equal(t, PassiveSuite{
		Version:            "passive-v1",
		Eligibility:        "openai_chat_text_v1",
		UsageRule:          "zero_usage_missing_final_format_v1",
		RequestIDClass:     "rid-class-v1",
		RequestIDHeaders:   []string{"request-id", "x-request-id", "x-oneapi-request-id", "apim-request-id", "x-amzn-requestid", "x-ms-request-id"},
		CurrentHours:       24,
		ReferenceHours:     168,
		AlarmCooldownHours: 24,
		FlagTTLHours:       72,
		Token: PassiveTokenRule{FramingMinL1Agree: 10, MaxTextBytes: 65536, P0: 0.02, Alpha: 0.01, MinChecked: 30,
			MinMismatches: 3, OffsetShare: 0.8, DeltaClip: 64},
		Latency: PassiveLatencyRule{
			HistVersion:         "v1",
			TTFTEdgesMs:         ttftEdges,
			LatencyEdgesMs:      append(slices.Clone(ttftEdges), 289631, 409600, 579262),
			TPSEdges:            []float64{1, 1.414, 2, 2.828, 4, 5.657, 8, 11.31, 16, 22.63, 32, 45.25, 64, 90.51, 128, 181, 256, 362, 512, 724.1, 1024},
			MinGenMillis:        200,
			MinCompletionTokens: 32,
			MinCurrent:          100,
			MinReference:        300,
			PoolMinExpected:     5,
			Alpha:               0.001,
			JSMinBits:           0.10,
			TTFTCVMin:           1.5,
			TTFTCVRatio:         2.0,
			TPSCVMin:            0.6,
			TPSCVRatio:          1.5,
		},
		Purity: PassivePurityRule{CacheMinPromptTokens: 1024, RefMinRate: 0.2, MinReference: 50, MinCurrent: 30,
			Alpha: 0.001, UsageMissingRate: 0.5, UsageMissingMin: 20},
	}, *def.Suite.Passive)
	// The validity rule gives the reasons in the order AnswerText checks
	// them: a non-2xx reply is "status" even when it carries an error object.
	assert.Contains(t, def.Suite.Audit.Validity, "checked in this order: error (a request error), status (an HTTP status outside 2xx), error (an error object in a 2xx response), finish_length, finish_content_filter, finish_error or finish_tool_calls")
	assert.Contains(t, def.Suite.Audit.Validity, "empty (no text after trimming surrounding white space)")
	for name, test := range map[string]string{
		"audit_l1_mode":     "flag_only",
		"audit_lineup_mode": "advisory",
		"audit_l0_mode":     "flag_only",
		"attribution":       "fc_multinomial_laplace1_softmax",
		"monitor_reset":     "after_conclusive_alarm_confirm",
		"bh_timing":         "provisional_final_utc_day",
		"passive_token":     "binomial_upper_tail_p0",
		"passive_latency":   "g_test_pooled_js_floor_cv_ratio",
		"passive_purity":    "zero_run_wilson_lower",
	} {
		assert.Equal(t, test, def.Tests[name], name)
	}
	// The seed rule names the domains the audit seed and its streams hash.
	for _, part := range []string{`"fp-audit-seed-v1|"`, `"fp-audit-stream-v1|"`, "sorted and joined by", "crypto/rand"} {
		assert.Contains(t, def.Suite.Audit.Seed, part)
	}
	require.NoError(t, def.Suite.Audit.Validate())
	require.NoError(t, def.Suite.Passive.Validate())

	v1, err := ActivateMethod(def, 100)
	require.NoError(t, err)
	assert.Equal(t, "v1", v1.Version)
	assert.Equal(t, model.FpMethodStatusActive, v1.Status)
	def.Version = "v1"
	canonical, err := CanonicalJSON(def)
	require.NoError(t, err)
	assert.Equal(t, string(canonical), string(v1.Definition))
	sum := sha256.Sum256(canonical)
	assert.Equal(t, hex.EncodeToString(sum[:]), v1.SuiteHash)
	hash, err := SuiteHash(def)
	require.NoError(t, err)
	assert.Equal(t, v1.SuiteHash, hash)

	same, err := ActivateMethod(CurrentMethodDefinition(s), 200)
	require.NoError(t, err)
	assert.Equal(t, v1.Id, same.Id, "an unchanged definition keeps its version")
	active, err := EnsureActiveMethod(300)
	require.NoError(t, err)
	assert.Equal(t, v1.Id, active.Id)

	changed := CurrentMethodDefinition(s)
	changed.Thresholds.AlphaAudit = 0.02
	v2, err := ActivateMethod(changed, 400)
	require.NoError(t, err)
	assert.Equal(t, "v2", v2.Version)
	versions, err := model.ListFpMethodVersions()
	require.NoError(t, err)
	statuses := map[string]string{}
	for _, v := range versions {
		statuses[v.Version] = v.Status
	}
	assert.Equal(t, map[string]string{"v1": model.FpMethodStatusSuperseded, "v2": model.FpMethodStatusActive}, statuses)
	loaded, err := LoadMethodDefinition(v2)
	require.NoError(t, err)
	assert.Equal(t, "v2", loaded.Version)
	assert.Equal(t, 0.02, loaded.Thresholds.AlphaAudit)

	v2.Definition = model.LongText(strings.Replace(string(v2.Definition), `"alpha_audit":0.02`, `"alpha_audit":0.05`, 1))
	_, err = LoadMethodDefinition(v2)
	var message *common.Message
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Method version {{version}} does not match its suite hash", message.Key)

	invalid := CurrentMethodDefinition(s)
	invalid.Thresholds.AlphaAudit = 0.9
	_, err = ActivateMethod(invalid, 500)
	require.Error(t, err)
	// Batches an audit could never test are refused: a KBF batch below the
	// layer's minimum of valid answers, an FC batch below its minimum of
	// tested questions.
	for _, shrink := range []func(d *MethodDefinition){
		func(d *MethodDefinition) { d.Suite.KBF.BatchSize = d.Thresholds.KBFMinValid - 1 },
		func(d *MethodDefinition) { d.Suite.FC.QuestionsPerBatch = d.Thresholds.FCMinQuestions - 1 },
	} {
		small := CurrentMethodDefinition(s)
		shrink(&small)
		_, err = ActivateMethod(small, 600)
		require.ErrorAs(t, err, &message)
		assert.Equal(t, "A KBF batch needs at least {{kbf}} items and an FC batch at least {{fc}} questions", message.Key)
	}
	versions, err = model.ListFpMethodVersions()
	require.NoError(t, err)
	assert.Len(t, versions, 2, "a refused definition creates no version")

	// The audit and passive suites are checked value by value, and a suite
	// that fails its check is refused at activation; the error names the
	// value by its path in the definition.
	for _, row := range []struct {
		name string
		edit func(a *AuditSuite)
	}{
		{"audit.l1.evidence", func(a *AuditSuite) { a.L1.Evidence = AuditModeAdvisory }},
		{"audit.lineup.evidence", func(a *AuditSuite) { a.Lineup.Evidence = AuditModeHard }},
		{"audit.l0.evidence_basis", func(a *AuditSuite) { a.L0.Evidence = AuditModeHard }},
		{"audit.l1.evidence_basis", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, []string{"eval:7"} }},
		{"audit.lineup.evidence_basis", func(a *AuditSuite) {
			a.Lineup.Evidence, a.Lineup.EvidenceBasis = AuditModeScored, []string{"eval:07@3"}
		}},
		// A layer in its starting mode cites no basis, since nothing would
		// check it against the stored evaluations.
		{"audit.l1.evidence_basis", func(a *AuditSuite) { a.L1.EvidenceBasis = []string{"eval:1@1"} }},
		{"audit.schedule.l1_placement", func(a *AuditSuite) { a.Schedule.L1Placement[0] = [2]float64{0, 0.5} }},
		{"audit.schedule.l0_placement", func(a *AuditSuite) { a.Schedule.L0Placement = [2]float64{0.8, 0.2} }},
		{"audit.schedule.stream_share", func(a *AuditSuite) { a.Schedule.StreamShare = math.NaN() }},
		{"audit.l1.exclude_on_e2e", func(a *AuditSuite) { a.L1.ExcludeOnE2E = []string{"tok_missing"} }},
		{"audit.l1.strings_per_round", func(a *AuditSuite) { a.L1.StringsPerRound = 11 }},
		{"audit.triggers.confirm_delay_minutes", func(a *AuditSuite) { a.Triggers.ConfirmDelayMinutes = [2]int{55, 5} }},
		{"audit.drift.fc_fraction", func(a *AuditSuite) { a.Drift.FCFraction = 0 }},
		{"audit.channel_diag.fc_samples", func(a *AuditSuite) { a.ChannelDiag.FCSamples = 0 }},
		{"audit.results_hash", func(a *AuditSuite) { a.ResultsHash = "probe-results-v1" }},
	} {
		audit := DefaultAuditSuite()
		row.edit(&audit)
		require.ErrorAs(t, audit.Validate(), &message, row.name)
		assert.Equal(t, "Fingerprint threshold {{name}} is out of range", message.Key, row.name)
		assert.Equal(t, row.name, message.Params["name"])
	}
	for name, edit := range map[string]func(p *PassiveSuite){
		"passive.latency.ttft_edges_ms": func(p *PassiveSuite) { p.Latency.TTFTEdgesMs[3] = p.Latency.TTFTEdgesMs[2] },
		"passive.latency.tps_edges":     func(p *PassiveSuite) { p.Latency.TPSEdges = append(p.Latency.TPSEdges, math.Inf(1)) },
		"passive.token.p0":              func(p *PassiveSuite) { p.Token.P0 = 0.5 },
		"passive.token.alpha":           func(p *PassiveSuite) { p.Token.Alpha = 0 },
		"passive.token.max_text_bytes":  func(p *PassiveSuite) { p.Token.MaxTextBytes = 1<<20 + 1 },
		"passive.reference_hours":       func(p *PassiveSuite) { p.ReferenceHours = 0 },
		"passive.purity.min_current":    func(p *PassiveSuite) { p.Purity.MinCurrent = 0 },
	} {
		passive := DefaultPassiveSuite()
		edit(&passive)
		require.ErrorAs(t, passive.Validate(), &message, name)
		assert.Equal(t, "Fingerprint threshold {{name}} is out of range", message.Key, name)
		assert.Equal(t, name, message.Params["name"])
	}
	badAudit := CurrentMethodDefinition(s)
	badAudit.Suite.Audit.Schedule.StreamShare = 2
	_, err = ActivateMethod(badAudit, 650)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "audit.schedule.stream_share", message.Params["name"])
	badPassive := CurrentMethodDefinition(s)
	badPassive.Suite.Passive.Latency.LatencyEdgesMs[0] = math.NaN()
	_, err = ActivateMethod(badPassive, 660)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "passive.latency.latency_edges_ms", message.Params["name"])
	// The tests must state the mode the audit suite sets for each layer.
	unstated := CurrentMethodDefinition(s)
	unstated.Tests["audit_lineup_mode"] = AuditModeScored
	_, err = ActivateMethod(unstated, 670)
	require.ErrorContains(t, err, "audit_lineup_mode")

	// Evaluation keys are <scenario>[/<aspect>] with a spec §13.1 base name
	// before the scenario's first "-", at most 64 bytes; each criterion is
	// fp-eval-criterion/v1.
	registered := DefaultAuditSuite()
	registered.Evaluation = map[string]string{
		"honest":              "result:REJECT",
		"honest/l1":           "flag:l1_mismatch|flag:l1_mixed_routing",
		"honest/lineup":       "layer_p<=lineup:0.01",
		"hidden_prompt":       "result:REJECT|flag:hidden_prompt|hard:L1_mismatch",
		"mix_0.1-sticky_b":    "result:REJECT|result:INCONCLUSIVE",
		"substitute_adjacent": "layer_p<=kbf:0.01|layer_p<=fc:1",
	}
	require.NoError(t, registered.Validate())
	for _, row := range []struct {
		key, criterion string
		badKey         bool
	}{
		{key: "sentinel", criterion: "result:REJECT", badKey: true},
		{key: "Honest", criterion: "result:REJECT", badKey: true},
		{key: "honest/", criterion: "result:REJECT", badKey: true},
		{key: "honest/aspect_of_sixteen", criterion: "result:REJECT", badKey: true},
		{key: "honest/l1/x", criterion: "result:REJECT", badKey: true},
		{key: "honest-" + strings.Repeat("a", 42), criterion: "result:REJECT", badKey: true},
		{key: "honest", criterion: ""},
		{key: "honest", criterion: "result:REJECT | flag:hidden_prompt"},
		{key: "honest", criterion: "result:reject"},
		{key: "honest", criterion: "result:REJECT||flag:x"},
		{key: "honest", criterion: "p_audit<=0.01"},
		{key: "honest", criterion: "layer_p<=lineup:0"},
		{key: "honest", criterion: "layer_p<=lineup:1.5"},
		{key: "honest", criterion: "layer_p<=:0.5"},
		// Only a layer that carries a p can be named: a misspelt layer, or L1
		// and L0, which give an outcome and no p, would never match.
		{key: "honest/lineup", criterion: "layer_p<=linuep:0.05"},
		{key: "honest/l1", criterion: "layer_p<=l1:0.05"},
	} {
		audit := DefaultAuditSuite()
		audit.Evaluation = map[string]string{row.key: row.criterion}
		err := audit.Validate()
		require.Error(t, err, row.key+" "+row.criterion)
		if row.badKey {
			require.ErrorAs(t, err, &message)
			assert.Equal(t, "Evaluation scenario {{scenario}} is not valid", message.Key)
			assert.Equal(t, row.key, message.Params["scenario"])
			continue
		}
		assert.ErrorContains(t, err, "evaluation criterion", row.criterion)
	}

	// A version activated before phase 2 has neither suite nor the new test
	// names: its stored bytes leave both out, so it keeps loading and
	// verifying, and the current method is a new version after it.
	old := CurrentMethodDefinition(s)
	old.Suite.Audit, old.Suite.Passive = nil, nil
	for _, name := range []string{"audit_l1_mode", "audit_lineup_mode", "audit_l0_mode", "attribution", "monitor_reset", "bh_timing", "passive_token", "passive_latency", "passive_purity"} {
		delete(old.Tests, name)
	}
	v3, err := ActivateMethod(old, 700)
	require.NoError(t, err)
	assert.NotContains(t, string(v3.Definition), `"audit":`)
	assert.NotContains(t, string(v3.Definition), `"passive":`)
	loadedOld, err := LoadMethodDefinition(v3)
	require.NoError(t, err)
	assert.Nil(t, loadedOld.Suite.Audit)
	assert.Nil(t, loadedOld.Suite.Passive)
	v4, err := ActivateMethod(CurrentMethodDefinition(s), 800)
	require.NoError(t, err)
	assert.Equal(t, "v4", v4.Version)
	loadedNew, err := LoadMethodDefinition(v4)
	require.NoError(t, err)
	require.NotNil(t, loadedNew.Suite.Audit)
	assert.Equal(t, DefaultAuditSuite(), *loadedNew.Suite.Audit)
	assert.Equal(t, DefaultPassiveSuite(), *loadedNew.Suite.Passive)
}

// TestReferenceProfiles checks the stored parameter profiles: every default
// validates and round-trips, hand-edited profiles are parsed strictly, and
// a substitute of the target's vendor answers with the target's audit
// parameters (phase-0 report §6.3) while another vendor keeps its own.
func TestReferenceProfiles(t *testing.T) {
	for _, vendor := range []string{VendorOpenAI, VendorAnthropic, VendorGoogle} {
		for _, source := range []string{SourceTypeOfficial, SourceTypeOpenRouter} {
			for _, reasoning := range []bool{true, false} {
				p := DefaultReferenceProfile(vendor, source, reasoning)
				require.NoError(t, p.Validate(), "%s %s %v", vendor, source, reasoning)
				text, err := common.Marshal(p)
				require.NoError(t, err)
				parsed, err := ParseReferenceProfile(string(text))
				require.NoError(t, err)
				assert.Equal(t, p, parsed)
			}
		}
	}
	reasoning := DefaultReferenceProfile(VendorOpenAI, SourceTypeOfficial, true)
	assert.Equal(t, "low", reasoning.Audit.ReasoningEffort)
	assert.Equal(t, OutputLimits{FC: 1024, KBF: 2048, Lineup: 2048, Generation: 16000}, reasoning.Limits)

	invalid := map[string]string{
		`{"limit":{}}`: "Unknown parameter profile field: {{field}}",
		`{"audit":{"reasoning_efort":"low"},"limits":{"fc":1,"kbf":1,"lineup":1,"generation":1}}`: "Unknown parameter profile field: {{field}}",
		`not json`: "The parameter profile is not valid JSON",
		`{"audit":{"reasoning_effort":"ultra"},"limits":{"fc":1,"kbf":1,"lineup":1,"generation":1}}`: "Reasoning effort of the {{profile}} parameters must be one of: {{values}}",
		`{"variant":{"thinking":"always"},"limits":{"fc":1,"kbf":1,"lineup":1,"generation":1}}`:      "Thinking mode of the {{profile}} parameters must be one of: {{values}}",
		`{"variant":{"temperature":3},"limits":{"fc":1,"kbf":1,"lineup":1,"generation":1}}`:          "Temperature of the {{profile}} parameters must be between 0 and 2",
		`{"limits":{"fc":0,"kbf":1,"lineup":1,"generation":1}}`:                                      "Output token limit {{name}} must be an integer between {{min}} and {{max}}",
		`{"upstream_model":"a b","limits":{"fc":1,"kbf":1,"lineup":1,"generation":1}}`:               "Model name {{model}} is invalid",
	}
	for text, key := range invalid {
		_, err := ParseReferenceProfile(text)
		var message *common.Message
		require.ErrorAs(t, err, &message, text)
		assert.Equal(t, key, message.Key, text)
	}
	_, err := ParseReferenceProfile(`{"audit":{"reasoning_efort":"low"}}`)
	var message *common.Message
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "audit.reasoning_efort", message.Params["field"])

	fromRow, err := ReferenceProfileOf(&model.FpReference{Vendor: VendorAnthropic, SourceType: SourceTypeOpenRouter})
	require.NoError(t, err)
	assert.Equal(t, DefaultReferenceProfile(VendorAnthropic, SourceTypeOpenRouter, true), fromRow)
	assert.Equal(t, "vendor-x/model-y", ReferenceProfile{UpstreamModel: "vendor-x/model-y"}.RequestModel("model-a"))
	assert.Equal(t, "model-a", ReferenceProfile{}.RequestModel("model-a"))

	temperature := 0.7
	target := ReferenceProfile{Audit: ParamsProfile{ReasoningEffort: "low", Temperature: &temperature}, Limits: OutputLimits{FC: 1024, KBF: 2048, Lineup: 2048, Generation: 16000}}
	sub := ReferenceProfile{UpstreamModel: "sub-upstream", Audit: ParamsProfile{ReasoningEffort: "none", OmitTemperature: true},
		Variant: ParamsProfile{ReasoningEffort: "medium"}, Limits: OutputLimits{FC: 32, KBF: 4096, Lineup: 512, Generation: 4096}}
	got := SubstituteProfile(target, VendorOpenAI, sub, VendorOpenAI)
	assert.Equal(t, ReferenceProfile{
		UpstreamModel: "sub-upstream",
		Audit:         ParamsProfile{ReasoningEffort: "low", Temperature: &temperature, OmitTemperature: true},
		Variant:       ParamsProfile{ReasoningEffort: "medium"},
		Limits:        OutputLimits{FC: 1024, KBF: 4096, Lineup: 2048, Generation: 16000},
	}, got)
	temperature = 1
	assert.Equal(t, 0.7, *got.Audit.Temperature, "the substitute's profile does not share the target's values")
	assert.Equal(t, sub, SubstituteProfile(target, VendorOpenAI, sub, VendorAnthropic), "another vendor keeps its own parameters")
}

// TestDepsAndReferenceSources checks the injected dependencies (seeded
// streams named by labels) and where a reference's credentials come from:
// its sealed key, or the first enabled key and the origin of its channel,
// never a disabled channel.
func TestDepsAndReferenceSources(t *testing.T) {
	d := Deps{Seed: 7}
	assert.Equal(t, d.NewRand("registration", "1").Uint64(), d.NewRand("registration", "1").Uint64())
	assert.NotEqual(t, d.NewRand("ab", "c").Uint64(), d.NewRand("a", "bc").Uint64(), "labels are length-prefixed")
	assert.NotEqual(t, d.NewRand("x").Uint64(), Deps{Seed: 8}.NewRand("x").Uint64())
	previous := configuredDeps.Load()
	t.Cleanup(func() { configuredDeps.Store(previous) })
	Configure(Deps{})
	current := CurrentDeps()
	require.NotNil(t, current.Now)
	require.NotNil(t, current.NewExecutor)
	var message *common.Message
	_, err := current.NewExecutor(&model.FpReference{})
	require.ErrorAs(t, err, &message, "the package never builds an HTTP client of its own")
	assert.Equal(t, "The fingerprint HTTP client is not configured", message.Key)

	useTestDatabase(t)
	sealed, err := Seal([]byte(testAPIKey))
	require.NoError(t, err)
	row := &model.FpReference{Id: 3, ModelKey: "model-a", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKeyEnc: sealed}
	cfg, err := ReferenceDirectConfig(row)
	require.NoError(t, err)
	assert.Equal(t, DirectConfig{SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, APIKey: testAPIKey}, cfg)
	executor, err := NewReferenceExecutor(row, http.DefaultClient)
	require.NoError(t, err)
	assert.IsType(t, &DirectExecutor{}, executor)

	base := "https://openrouter.ai/api"
	channel := &model.Channel{Id: 5, Type: constant.ChannelTypeOpenRouter, Name: "router", Key: "disabled-key-1\nsk-or-123456789", Status: common.ChannelStatusEnabled, BaseURL: &base}
	channel.ChannelInfo.IsMultiKey = true
	channel.ChannelInfo.MultiKeyStatusList = map[int]int{0: common.ChannelStatusManuallyDisabled}
	require.NoError(t, model.DB.Create(channel).Error)
	viaChannel := &model.FpReference{Id: 4, ModelKey: "vendor-x/model-y", SourceType: SourceTypeOpenRouter, Vendor: VendorAnthropic, ChannelId: 5, ProviderOnly: `["anthropic"]`}
	cfg, err = ReferenceDirectConfig(viaChannel)
	require.NoError(t, err)
	assert.Equal(t, DirectConfig{SourceType: SourceTypeOpenRouter, Vendor: VendorAnthropic, BaseURL: "https://openrouter.ai", APIKey: "sk-or-123456789", ProviderOnly: []string{"anthropic"}}, cfg)

	failures := []struct {
		ref *model.FpReference
		key string
	}{
		{&model.FpReference{Id: 6, SourceType: SourceTypeOfficial, Vendor: VendorOpenAI}, "Reference {{id}} has no API key"},
		{&model.FpReference{Id: 7, SourceType: SourceTypeOpenRouter, Vendor: VendorAnthropic, APIKeyEnc: sealed, ProviderOnly: "[anthropic"}, "The provider list of reference {{id}} is not valid JSON"},
		{&model.FpReference{Id: 8, SourceType: SourceTypeOpenRouter, Vendor: VendorAnthropic, ChannelId: 99, ProviderOnly: `["anthropic"]`}, "Reference channel {{id}} was not found"},
		{&model.FpReference{Id: 9, SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, BaseURL: "https://api.openai.com.evil.example", APIKeyEnc: sealed}, "Base URL host must be {{host}} for this source"},
	}
	for _, c := range failures {
		_, err := ReferenceDirectConfig(c.ref)
		require.ErrorAs(t, err, &message, c.key)
		assert.Equal(t, c.key, message.Key)
	}
	require.NoError(t, model.DB.Model(&model.Channel{}).Where("id = ?", 5).Update("status", common.ChannelStatusManuallyDisabled).Error)
	_, err = ReferenceDirectConfig(viaChannel)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Reference channel {{id}} is disabled", message.Key)
}

// fakeMintBody is a Responses answer with an encrypted reasoning item and a
// tool call: the signature probe of the L0 self-check.
const fakeMintBody = `{"status":"completed","output":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"gAAAAABfake"},` +
	`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_time","arguments":"{\"city\":\"Tokyo\"}"}],"input_transformations":[]}`

var (
	fakeListEntries  = regexp.MustCompile(`List (\d+) entries`)
	fakeWritePrompts = regexp.MustCompile(`Write (\d+) new prompts`)
)

// fakeSource is a reference source that answers the registration probes
// deterministically. KBF values come from a hash of the subject; the
// discriminator gives another value for two thirds of the subjects and the
// target's stable value where the target listed another one; the
// target answers a fixed eleventh of the subjects unstably during
// selection and, after selection, gives another value on a fixed 1-in-25
// of its (subject, ask) pairs, so its self-agreement is high but not
// perfect. FC answers follow a fixed cycle per prompt. L1 counts are the
// runes of the text plus 3 on both sources (one tokenizer family).
type fakeSource struct {
	disc bool
	// rejectEffort makes the source answer 400 to that reasoning effort.
	rejectEffort string
	// failAfter > 0 answers 401 to every request after that many.
	failAfter atomic.Int64
	// panicOn makes a request whose text starts with it panic.
	panicOn string
	// fcAnswer, when set, is the answer to every FC question after the
	// source's first fcAnswerAfter answers to it.
	fcAnswer      string
	fcAnswerAfter int
	// fcBlankEvery > 0 answers a blank to every fcBlankEvery-th ask of an
	// FC question.
	fcBlankEvery int
	// err is returned by every request when set.
	err   error
	calls atomic.Int64

	mu        sync.Mutex
	asks      map[string]int
	generated int
	cacheRuns int
	// generationLeft and answerLeft are the longest time left before the
	// deadline of a generation request and of any other request.
	generationLeft, answerLeft time.Duration
}

// fakeHash is a stable hash of the parts.
func fakeHash(parts ...string) uint64 {
	h := fnv.New64a()
	for _, p := range parts {
		_, _ = io.WriteString(h, p+"\x00")
	}
	return h.Sum64()
}

// fakeKBFValue is the target's stable answer for subject in domain d.
func fakeKBFValue(d probe.KBFDomain, subject string) float64 {
	h := fakeHash(d.ID, subject)
	if d.ID == "chromosome_2n" {
		return float64(10 + 2*(h%700))
	}
	return float64(50 + h%900)
}

// fakeOffset is a difference outside the match rule of d.
func fakeOffset(d probe.KBFDomain) float64 {
	if d.Rule.Kind == probe.MatchAbs {
		return 7
	}
	return 2
}

// fakeGeneratedValue is the value the target lists when it generates
// subject: its stable answer, except for a thirteenth of the subjects whose
// listed value it does not repeat when asked.
func fakeGeneratedValue(d probe.KBFDomain, subject string) float64 {
	if fakeHash(subject)%13 == 0 {
		return fakeKBFValue(d, subject) + 3*fakeOffset(d)
	}
	return fakeKBFValue(d, subject)
}

// fakeUsage is a usage report without reasoning tokens.
func fakeUsage(input, output int) ProbeUsage {
	reasoning := 0
	return ProbeUsage{Input: &input, Output: &output, Reasoning: &reasoning}
}

// refuse returns the failure the source is set up to answer req with, if
// any: an authentication error after failAfter requests, a panic, or a
// rejected reasoning effort.
func (f *fakeSource) refuse(text string, req ProbeRequest) (ProbeResponse, bool) {
	if fail := f.failAfter.Load(); f.calls.Add(1) > fail && fail > 0 {
		return ProbeResponse{Status: 401, Error: &UpstreamError{Status: 401, Code: "invalid_api_key", Message: "bad key"}}, true
	}
	if f.panicOn != "" && strings.HasPrefix(text, f.panicOn) {
		panic("fake upstream parser failure")
	}
	if f.rejectEffort != "" && req.Params.ReasoningEffort == f.rejectEffort {
		return ProbeResponse{Status: 400, Error: &UpstreamError{Status: 400, Code: "unsupported_value", Message: "unsupported reasoning effort"}}, true
	}
	return ProbeResponse{}, false
}

// ask counts the answers given to one question so far, this one included.
func (f *fakeSource) ask(question string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asks == nil {
		f.asks = map[string]int{}
	}
	f.asks[question]++
	return f.asks[question]
}

// Do answers the probe of each registration step, recognized by its text.
func (f *fakeSource) Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	text := req.Messages[len(req.Messages)-1].Content
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		f.mu.Lock()
		if fakeListEntries.MatchString(text) || fakeWritePrompts.MatchString(text) {
			f.generationLeft = max(f.generationLeft, left)
		} else {
			f.answerLeft = max(f.answerLeft, left)
		}
		f.mu.Unlock()
	}
	if f.err != nil {
		f.calls.Add(1)
		return ProbeResponse{}, f.err
	}
	if resp, refused := f.refuse(text, req); refused {
		return resp, nil
	}
	answer := func(s string) (ProbeResponse, error) {
		return ProbeResponse{Status: 200, Text: s, FinishReason: FinishStop, Usage: fakeUsage(len(text)/4+5, 10), Envelope: "choices,usage{completion_tokens,prompt_tokens}"}, nil
	}
	switch {
	case req.MaxTokens < 0:
		return ProbeResponse{Status: 400, Envelope: "error{code,message,type}",
			Error: &UpstreamError{Status: 400, Type: "invalid_request_error", Code: "integer_below_min_value"}}, nil
	case req.Protocol == ProtocolOpenAIResponses && len(req.Tools) > 0:
		return ProbeResponse{Status: 200, Body: []byte(fakeMintBody), FinishReason: FinishToolCalls, Usage: fakeUsage(100, 50)}, nil
	case strings.HasPrefix(text, "Reference note"):
		f.mu.Lock()
		f.cacheRuns++
		cached := 0
		if f.cacheRuns%2 == 0 {
			cached = 1024
		}
		f.mu.Unlock()
		resp, err := answer("ready")
		resp.Usage.Cached = &cached
		return resp, err
	case text == l3NormalPrompt:
		return answer("ready")
	case strings.HasPrefix(text, "Name a colour for card"):
		n := f.ask(text)
		if f.fcBlankEvery > 0 && n%f.fcBlankEvery == 0 {
			return answer(" ")
		}
		if f.fcAnswer != "" && n > f.fcAnswerAfter {
			return answer(f.fcAnswer)
		}
		cycle := []string{"Red", "blue", "Red.", "green", " red", "Blue"}
		if f.disc {
			cycle = []string{"green", "violet", "green", "red"}
		}
		return answer(cycle[(n-1)%len(cycle)])
	}
	if m := fakeListEntries.FindStringSubmatch(text); m != nil {
		count, _ := strconv.Atoi(m[1])
		for _, d := range probe.KBFDomains {
			if !strings.Contains(text, d.ValueHint) {
				continue
			}
			var b strings.Builder
			f.mu.Lock()
			for range count {
				f.generated++
				subject := fmt.Sprintf("Specimen %s %d", d.ID[:4], f.generated)
				fmt.Fprintf(&b, "%s | %v\n", subject, fakeGeneratedValue(d, subject))
			}
			f.mu.Unlock()
			return answer(b.String())
		}
	}
	if m := fakeWritePrompts.FindStringSubmatch(text); m != nil {
		count, _ := strconv.Atoi(m[1])
		var b strings.Builder
		f.mu.Lock()
		for range count {
			f.generated++
			fmt.Fprintf(&b, "Name a colour for card %d. Output only its name.\n", f.generated)
		}
		f.mu.Unlock()
		return answer(b.String())
	}
	for _, d := range probe.KBFDomains {
		prefix, suffix, _ := strings.Cut(d.Question, probe.KBFSubjectPlaceholder)
		subject, ok := strings.CutPrefix(text, prefix)
		if !ok {
			continue
		}
		if subject, ok = strings.CutSuffix(subject, suffix+" Answer with the number only."); !ok {
			continue
		}
		value, offset := fakeKBFValue(d, subject), fakeOffset(d)
		n := f.ask(text)
		switch {
		case f.disc && fakeHash(subject)%13 == 0:
			// Differs from the listed value, agrees with the stable answer:
			// only the re-check against the reference value rejects it.
		case f.disc && fakeHash(subject)%3 != 0:
			value += offset
		case !f.disc && n == 2 && fakeHash(subject)%11 == 0:
			value += 2 * offset
		case !f.disc && n > 4 && fakeHash(subject, strconv.Itoa(n))%25 == 0:
			value += 2 * offset
		}
		return answer(strconv.FormatFloat(value, 'f', -1, 64))
	}
	return answer("?")
}

// CountInputTokens counts runes plus 3 per message, and the replayed
// history with 25 more tokens when it holds the reasoning item.
func (f *fakeSource) CountInputTokens(_ context.Context, req ProbeRequest) (int, error) {
	text := req.Messages[len(req.Messages)-1].Content
	if resp, refused := f.refuse(text, req); refused {
		return 0, resp.Error
	}
	n := 0
	for _, m := range req.Messages {
		n += len([]rune(m.Content)) + 3
	}
	if len(req.RawHistory) > 0 {
		n += 10
		if bytes.Contains(req.RawHistory, []byte(`"type":"reasoning"`)) {
			n += 25
		}
	}
	return n, nil
}

// billingSource passes requests to a fake source and adds what each answer
// costs at its reference's prices to the shared bill, then calls check.
type billingSource struct {
	*fakeSource
	ref   *model.FpReference
	bill  *billing
	check func()
}

// billing is the money the fake sources billed.
type billing struct {
	mu  sync.Mutex
	usd float64
}

func (b billingSource) Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	resp, err := b.fakeSource.Do(ctx, req)
	if resp.Usage.Input != nil && resp.Usage.Output != nil {
		b.bill.mu.Lock()
		b.bill.usd += tokenCostUSD(b.ref, int64(*resp.Usage.Input), int64(*resp.Usage.Output))
		b.bill.mu.Unlock()
	}
	b.check()
	return resp, err
}

// registrationFixture is a target and a discriminator reference (both
// official, one vendor), their fake sources, small method settings and the
// injected dependencies.
type registrationFixture struct {
	target, disc *model.FpReference
	sources      map[string]*fakeSource
	settings     operation_setting.FingerprintSetting
	options      RegistrationOptions
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	t.Helper()
	useTestDatabase(t)
	delays := registrationRetryDelays
	registrationRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	previous := configuredDeps.Load()
	t.Cleanup(func() {
		registrationRetryDelays = delays
		configuredDeps.Store(previous)
	})

	f := &registrationFixture{
		sources: map[string]*fakeSource{"model-a": {}, "model-b": {disc: true, rejectEffort: "low"}},
		options: RegistrationOptions{KBFDomains: []string{"chromosome_2n", "building_height_m"}},
	}
	Configure(Deps{Seed: 11, NewExecutor: func(ref *model.FpReference) (ProbeExecutor, error) { return f.sources[ref.ModelKey], nil }})

	profile := func(reasoning bool) string {
		text, err := common.Marshal(DefaultReferenceProfile(VendorOpenAI, SourceTypeOfficial, reasoning))
		require.NoError(t, err)
		return string(text)
	}
	f.disc = &model.FpReference{ModelKey: "model-b", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, Role: model.FpReferenceRoleDiscriminator,
		ParamsProfile: profile(false), PriceInputPerM: 0.1, PriceOutputPerM: 0.4, Enabled: true}
	require.NoError(t, model.SaveFpReference(f.disc))
	f.target = &model.FpReference{ModelKey: "model-a", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, Role: model.FpReferenceRoleReference,
		ParamsProfile: profile(true), PriceInputPerM: 1.25, PriceOutputPerM: 10, Enabled: true}
	require.NoError(t, f.target.SetDiscriminatorIDs([]int64{f.disc.Id}))
	require.NoError(t, model.SaveFpReference(f.target))

	f.settings = *operation_setting.GetFingerprintSetting()
	s := &f.settings
	s.KBFBatchSize, s.KBFTargetItems, s.KBFGenerationPerRequest, s.KBFMaxGenerationRounds = 30, 60, 30, 4
	s.FCQuestionsPerBatch, s.FCReferenceSamples, s.FCHoldoutSamples, s.FCSubstituteSamples = 8, 20, 20, 20
	// 18 derivation answers are three turns of the fake's six-answer cycle,
	// so the reference answers start the cycle again.
	s.FCDerivationSamples = 18
	s.HonestControlRuns, s.SubstitutionControlRuns = 200, 100
	// One request at a time keeps the fake's per-question answers in a
	// fixed order, so the run is reproducible.
	s.RegistrationConcurrency, s.RequestTimeoutSeconds = 1, 10
	_, err := ActivateMethod(CurrentMethodDefinition(s), CurrentDeps().Now().Unix())
	require.NoError(t, err)
	return f
}

// startRun plans the registration with opts, confirms it and inserts the run.
func (f *registrationFixture) startRun(t *testing.T, opts RegistrationOptions) (RegistrationPlan, *model.FpRun) {
	t.Helper()
	plan, err := PlanRegistration(f.target, []*model.FpReference{f.disc}, opts, &f.settings)
	require.NoError(t, err)
	run, err := NewRegistrationRun(f.target, plan)
	require.NoError(t, err)
	require.NoError(t, model.CreateFpRun(run))
	return plan, run
}

// TestRegistrationEndToEnd registers a baseline against fake reference
// sources and checks what a registration promises: a run that fails midway
// resumes without repeating committed steps, the baseline becomes active
// with the measured L1, KBF, FC, L3 and L0 data and no secret probe text,
// the batches are sealed and match their Merkle roots, and the calibration
// report meets the honest false-positive bound and detects the substitute.
func TestRegistrationEndToEnd(t *testing.T) {
	f := newRegistrationFixture(t)
	plan, run := f.startRun(t, f.options)
	again, err := PlanRegistration(f.target, []*model.FpReference{f.disc}, f.options, &f.settings)
	require.NoError(t, err)
	assert.Equal(t, plan.Hash, again.Hash, "a plan is reproducible")
	assert.Len(t, plan.Hash, 64)
	assert.Equal(t, "v1", plan.MethodVersion)
	assert.Equal(t, []int64{f.disc.Id}, plan.DiscriminatorIDs)
	assert.Equal(t, RegistrationOptions{Layers: []string{LayerL1, LayerKBF, LayerFC, LayerL3, LayerL0}, KBFDomains: f.options.KBFDomains,
		KBFTargetItems: 60, FCQuestions: 8, MaxUSD: f.settings.RegistrationMaxUSD}, plan.Options)
	var stepNames []string
	for _, s := range plan.Steps {
		stepNames = append(stepNames, s.Name)
	}
	assert.Equal(t, []string{"l1", "fc_generation", "fc_derivation", "fc_reference", "fc_holdout", "fc_substitution",
		"kbf_generation", "kbf_discrimination", "kbf_stability", "kbf_self_check", "kbf_fresh", "kbf_substitution", "l3", "l0", "calibration"}, stepNames,
		"the plan lists the steps in run order: FC before KBF")
	assert.Positive(t, plan.Requests)
	assert.Positive(t, plan.CostUSD)
	assert.True(t, plan.Activates, "a registration with L1, KBF and FC activates its baseline")

	// Every answer is billed at the references' prices; at any moment the
	// run row records at least what was billed, so a resumed run (after a
	// crash, too) never spends past the confirmed cap.
	bill := &billing{}
	checks := 0
	Configure(Deps{Seed: 11, NewExecutor: func(ref *model.FpReference) (ProbeExecutor, error) {
		return billingSource{fakeSource: f.sources[ref.ModelKey], ref: ref, bill: bill, check: func() {
			if checks++; checks%25 != 0 {
				return
			}
			row, err := model.GetFpRun(run.Id)
			require.NoError(t, err)
			bill.mu.Lock()
			defer bill.mu.Unlock()
			assert.GreaterOrEqual(t, row.CostEstimate+1e-12, bill.usd, "the run row covers what was billed")
		}}, nil
	}})

	// The target stops answering at its first FC generation request, right
	// after its 37 L1 counts: the discriminator has not yet met the target's
	// parameters, and the resumed run must still find out that it rejects
	// them.
	f.sources["model-a"].failAfter.Store(37)
	err = RunRegistration(context.Background(), run.Id, nil)
	var message *common.Message
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Reference {{id}} rejected the request with HTTP {{status}}: {{message}}", message.Key)
	failed, err := model.GetFpRun(run.Id)
	require.NoError(t, err)
	var progress RegistrationProgress
	require.NoError(t, common.UnmarshalJsonStr(failed.Progress, &progress))
	assert.Equal(t, []string{"l1_target", "l1_disc_" + strconv.FormatInt(f.disc.Id, 10)}, progress.Completed)
	bill.mu.Lock()
	assert.InDelta(t, bill.usd, failed.CostEstimate, 1e-12, "a failed run records exactly what it spent")
	bill.mu.Unlock()

	// It stops again during the first KBF stability step, after the whole FC
	// layer: its 38 requests so far, one FC generation request, the answers
	// to the 8 FC questions and the 2 requests of the first KBF generation
	// round are followed by 10 stability answers.
	fcAnswers := f.settings.FCDerivationSamples + f.settings.FCReferenceSamples + f.settings.FCHoldoutSamples
	f.sources["model-a"].failAfter.Store(int64(38 + 1 + 8*fcAnswers + 2 + 10))
	err = RunRegistration(context.Background(), run.Id, nil)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Reference {{id}} rejected the request with HTTP {{status}}: {{message}}", message.Key)
	failed, err = model.GetFpRun(run.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusFailed, failed.Status)
	assert.Contains(t, failed.Error, "HTTP 401")
	baseline, err := model.GetFpBaseline(failed.BaselineId)
	require.NoError(t, err)
	assert.Equal(t, model.FpBaselineStatusFailed, baseline.Status, "a baseline that is not finished never counts")
	require.NoError(t, common.UnmarshalJsonStr(failed.Progress, &progress))
	completed := []string{"l1_target", "l1_disc_" + strconv.FormatInt(f.disc.Id, 10), "fc_generate"}
	for i := 1; i <= 8; i++ {
		completed = append(completed, fmt.Sprintf("fc_q%03d", i))
	}
	assert.Equal(t, append(completed, "kbf_r01_generate", "kbf_r01_discriminate"), progress.Completed,
		"every FC step runs before the KBF generation rounds")

	f.sources["model-a"].failAfter.Store(0)
	var reports [][2]int
	require.NoError(t, RunRegistration(context.Background(), run.Id, func(done, total int) { reports = append(reports, [2]int{done, total}) }))
	Configure(Deps{Seed: 11, NewExecutor: func(ref *model.FpReference) (ProbeExecutor, error) { return f.sources[ref.ModelKey], nil }})
	done, err := model.GetFpRun(run.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusSucceeded, done.Status)
	bill.mu.Lock()
	assert.InDelta(t, bill.usd, done.CostEstimate, 1e-12, "a finished run records exactly what it spent")
	bill.mu.Unlock()
	assert.Empty(t, done.Error)
	require.NotEmpty(t, reports)
	last := reports[len(reports)-1]
	assert.Equal(t, last[0], last[1], "progress reaches 100 percent only at the end")
	for _, r := range reports[:len(reports)-1] {
		assert.Less(t, r[0], r[1])
	}
	assert.Positive(t, done.CostEstimate)
	assert.LessOrEqual(t, done.CostEstimate, plan.MaxUSD)
	assert.True(t, strings.HasPrefix(string(done.LayerResults), "fpenc:v1:"), "the working state holds probe text and is sealed")
	l1Rows, err := model.ListFpProbeResults(run.Id, LayerL1, "")
	require.NoError(t, err)
	assert.Len(t, l1Rows, 2*12*3, "the resumed run did not repeat committed steps")
	require.NoError(t, RunRegistration(context.Background(), run.Id, nil), "a succeeded run is left alone")
	// Every request ran under a context deadline: the generation timeout
	// (300 s) for generation, the request timeout (10 s) for the others.
	target := f.sources["model-a"]
	assert.InDelta(t, 300, target.generationLeft.Seconds(), 5)
	assert.InDelta(t, 10, target.answerLeft.Seconds(), 5)
	assert.LessOrEqual(t, target.answerLeft, 10*time.Second)

	baseline, err = model.GetFpBaseline(done.BaselineId)
	require.NoError(t, err)
	assert.Equal(t, model.FpBaselineStatusActive, baseline.Status)
	assert.Equal(t, "v1", baseline.MethodVersion)
	assert.Positive(t, baseline.SampleCount)
	assert.Positive(t, baseline.CapturedAt)
	for _, secret := range []string{"Specimen", "colour for card"} {
		assert.NotContains(t, string(baseline.Data), secret, "probe texts stay in the sealed batches")
		assert.NotContains(t, string(baseline.Calibration), secret)
		assert.NotContains(t, done.Progress, secret)
	}

	var data BaselineData
	require.NoError(t, common.UnmarshalJsonStr(string(baseline.Data), &data))
	assert.Equal(t, [4]string{"model-a", SourceTypeOfficial, VendorOpenAI, string(ProtocolOpenAIChat)}, [4]string{data.ModelKey, data.SourceType, data.Vendor, string(data.Protocol)})
	wantVector := judge.L1Vector{}
	for _, s := range probe.L1Strings {
		wantVector[s.ID] = len([]rune(s.Text)) + 3
	}
	require.NotNil(t, data.L1)
	assert.Equal(t, BaselineL1{Method: "count_endpoint", Family: VendorOpenAI, Vector: wantVector}, *data.L1)

	require.NotNil(t, data.KBF)
	kbf := data.KBF
	assert.Equal(t, 60, kbf.Items)
	assert.Len(t, kbf.BatchIDs, 2)
	assert.Equal(t, "target", kbf.Stopped)
	assert.Equal(t, 60, kbf.NSelf)
	assert.Equal(t, judge.KBFP0(kbf.KSelf, kbf.NSelf, judge.DefaultThresholds()), kbf.P0)
	assert.Equal(t, 4*60, kbf.R0Answers, "r0 is measured on every fresh answer")
	assert.Less(t, kbf.R0, 0.1)
	assert.Positive(t, kbf.RejectedDiscrimination)
	assert.Positive(t, kbf.RejectedStability)
	assert.Positive(t, kbf.RejectedRecheck, "a discriminator agreeing with the stable reference value rejects the item")
	assert.Equal(t, 60, kbf.Domains["chromosome_2n"]+kbf.Domains["building_height_m"])

	require.NotNil(t, data.FC)
	assert.Equal(t, 8, data.FC.Questions)
	assert.Len(t, data.FC.BatchIDs, 1)
	assert.Equal(t, FCEmptyRuleInvalid, data.FC.EmptyRule, "the baseline states that empty FC answers were invalid")
	for id, counts := range data.FC.Counts {
		sum := 0
		for _, n := range counts {
			sum += n
		}
		assert.Equal(t, 20, sum, "question %s: the derivation answers are not counted", id)
		assert.Equal(t, []int{10, 7, 3, 0}, counts, "red, blue, green, other")
	}
	assert.Equal(t, 18, data.FC.DerivationSamples)
	derivationRows, err := model.ListFpProbeResults(run.Id, LayerFC, sourceFCDerivation)
	require.NoError(t, err)
	assert.Len(t, derivationRows, 8*18)

	require.NotNil(t, data.L3)
	assert.Equal(t, 200, data.L3.Normal.Status)
	assert.Equal(t, [3]any{400, "invalid_request_error", "integer_below_min_value"}, [3]any{data.L3.Error.Status, data.L3.Error.ErrorType, data.L3.Error.ErrorCode})
	assert.Equal(t, [2]int{0, 1024}, [2]int{data.L3.Cache.FirstCached, data.L3.Cache.SecondCached})
	require.NotNil(t, data.L0)
	assert.Equal(t, BaselineL0{Ran: true, Verdict: string(probe.L0Verified), Reason: "token_delta_positive_no_down_probe", Effort: "low", Attempts: 1,
		TokensWithBlock: data.L0.TokensWithoutBlock + 25, TokensWithoutBlock: data.L0.TokensWithoutBlock}, *data.L0)

	require.Len(t, data.Discriminators, 1)
	disc := data.Discriminators[0]
	assert.True(t, disc.OwnProfile, "the discriminator rejected the target's effort and answered with its own profile")
	assert.Equal(t, [2]any{1.0, 2 * 60}, [2]any{disc.G1, disc.G1Answers}, "the substitute disagrees with every accepted item in both passes")
	assert.Equal(t, wantVector, disc.L1.Vector)

	// Batches: sealed, matching their roots, reference answers equal to the
	// target's stable answers.
	batches, total, err := model.ListFpProbeBatches(model.FpProbeBatchFilter{BaselineID: baseline.Id}, 0, 0)
	require.NoError(t, err)
	assert.EqualValues(t, 3, total)
	var batchIDs []string
	require.NoError(t, common.UnmarshalJsonStr(string(done.BatchIds), &batchIDs))
	firstBank := map[string]bool{}
	for _, b := range batches {
		assert.Contains(t, batchIDs, b.BatchId)
		stored, err := model.GetFpProbeBatchByBatchID(b.BatchId)
		require.NoError(t, err)
		assert.True(t, stored.ContentEncrypted)
		assert.Equal(t, model.FpBatchStatusDraft, stored.Status)
		content, err := OpenBatch(stored)
		require.NoError(t, err)
		require.NoError(t, VerifyBatchRoot(content, stored.MerkleRoot))
		assert.Equal(t, "v1", content.MethodVersion)
		if content.Layer != LayerKBF {
			questions, err := content.FCQuestions()
			require.NoError(t, err)
			assert.Len(t, questions, 8)
			// Derived from the 18 derivation answers (red 9, blue 6, green
			// 3): every category reaches 1/10 of them and is a column.
			assert.Equal(t, []string{"red", "blue", "green"}, questions[0].Categories)
			assert.Equal(t, 3, questions[0].Separate)
			continue
		}
		items, err := content.KBFItems()
		require.NoError(t, err)
		assert.Len(t, items, 30)
		for _, item := range items {
			assert.Equal(t, fakeKBFValue(mustDomain(t, item.Domain), item.Subject), item.Ref, item.Subject)
			firstBank[item.Domain+"|"+item.Subject] = true
		}
	}

	var report CalibrationReport
	require.NoError(t, common.UnmarshalJsonStr(string(baseline.Calibration), &report))
	assert.Equal(t, "v1", report.MethodVersion)
	assert.Equal(t, baseline.Id, report.BaselineID)
	assert.Equal(t, "run:"+strconv.FormatInt(run.Id, 10), report.Scope)
	assert.Equal(t, CalibrationPools{KBFItems: 60, KBFBatches: 2, KBFHonestAnswers: 4 * 60, FCQuestions: 8, FCBatches: 1, FCHonestAnswers: 8 * 20, Substitutes: 1, L1Strings: 12}, report.Pools)
	assert.Equal(t, kbf.R0, report.R0)
	assert.Equal(t, 200, report.Honest.Runs)
	// Honest simulated audits have two valid layers (KBF and FC) and pass;
	// the combined false-positive rate meets the phase-1 bound of 1.5 α.
	assert.GreaterOrEqual(t, report.Honest.PassRate, 0.95, "%+v", report.Honest.Results)
	assert.Equal(t, 200, report.Honest.Layers[judge.LayerFC].Valid, "every honest audit tests the FC layer")
	assert.Equal(t, 200, report.Honest.Layers[judge.LayerKBF].Valid)
	assert.InEpsilon(t, 1, report.Honest.PassRate+report.Honest.InconclusiveRate+report.Honest.Rate, referenceTolerance)
	assert.LessOrEqual(t, report.Honest.Rate, 1.5*0.01, "phase-1 acceptance: honest false-positive rate at most 1.5 α")
	assert.Equal(t, CalibrationAcceptance{MaxFPR: 1.5 * 0.01, FPR: report.Honest.Rate, HonestFPROK: true,
		FPRUpper95: stats.ClopperPearsonUpper(report.Honest.Rejections, 200, 0.95), Upper95OK: report.Acceptance.FPRUpper95 <= 1.5*0.01}, report.Acceptance)
	assert.NotContains(t, report.Notes, "fc_layer_mostly_untested")
	assert.Equal(t, [2]int{200 * 8, 0}, [2]int{report.Honest.FCQuestionsDrawn, report.Honest.FCWithReplacement},
		"20 holdout answers per question give every simulated audit 10 answers without replacement")
	require.Len(t, report.Substitution, 1)
	assert.Equal(t, 1.0, report.Substitution[0].Rate, "every simulated substitution is rejected")
	assert.Equal(t, map[string]float64{"model-b": 1}, report.Distinguish)
	require.Len(t, report.Mix, 5)
	assert.GreaterOrEqual(t, report.Mix[4].Rate, 0.9, "half of the requests substituted")
	assert.Less(t, report.Mix[0].Rate, report.Mix[4].Rate)
	require.Len(t, report.MixSticky, 5)
	for i, m := range report.Mix {
		require.NotNil(t, m.Mix, "ε̂ is evaluated in every mix scenario")
		assert.Positive(t, m.Mix.Valid)
		assert.Equal(t, [2]float64{1, kbf.R0}, [2]float64{m.Mix.G1, m.Mix.R0})
		assert.InDelta(t, m.Epsilon, m.Mix.EpsMean, 0.05, "ε̂ follows ε (bias %v)", m.Mix.Bias)
		sticky := report.MixSticky[i]
		assert.Equal(t, [3]any{"mix_sticky", m.Epsilon, 10}, [3]any{sticky.Scenario, sticky.Epsilon, sticky.StickyRun})
		require.NotNil(t, sticky.Mix, "the interval coverage under sticky routing is reported")
		assert.Positive(t, sticky.Mix.Valid)
	}
	evals, err := model.ListFpEvalResults(baseline.Id)
	require.NoError(t, err)
	var scenarios []string
	for _, e := range evals {
		scenarios = append(scenarios, e.Scenario)
	}
	discID := strconv.FormatInt(f.disc.Id, 10)
	var wantScenarios []string
	for _, kind := range []string{"mix", "mix_sticky"} {
		for _, eps := range []string{"0.05", "0.1", "0.2", "0.3", "0.5"} {
			wantScenarios = append(wantScenarios, kind+":"+discID+":"+eps)
		}
	}
	assert.Equal(t, append([]string{"honest", "substitution:" + discID}, wantScenarios...), scenarios)
	assert.Equal(t, 200, evals[0].N)

	// A registration without KBF and FC cannot back an audit: it succeeds
	// with a partial baseline and the complete baseline stays active.
	partialOptions := f.options
	partialOptions.Layers = []string{LayerL1, LayerL3}
	partialPlan, partialRun := f.startRun(t, partialOptions)
	assert.False(t, partialPlan.Activates)
	require.NoError(t, RunRegistration(context.Background(), partialRun.Id, nil))
	partialRun, err = model.GetFpRun(partialRun.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusSucceeded, partialRun.Status)
	partial, err := model.GetFpBaseline(partialRun.BaselineId)
	require.NoError(t, err)
	assert.Equal(t, model.FpBaselineStatusPartial, partial.Status)
	active, err := model.GetActiveFpBaseline("model-a", SourceTypeOfficial)
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, baseline.Id, active.Id, "a partial registration supersedes nothing")

	// The model is registered again. The target repeats its generated lists
	// (a model asked the same question may), and once its FC reference
	// answers are taken it changes its answer to every FC question (as an
	// upstream update might), so its holdout answers no longer fit its
	// reference. No item of the earlier bank comes back in the new secret
	// batches, and no honest simulated audit can pass, so the new baseline
	// stays partial and the complete one stays active.
	target.mu.Lock()
	target.generated = 0
	target.asks = nil
	target.mu.Unlock()
	target.fcAnswer, target.fcAnswerAfter = "Violet", f.settings.FCDerivationSamples+f.settings.FCReferenceSamples
	f.settings.KBFMaxGenerationRounds = 12
	repeatOptions := f.options
	repeatOptions.KBFTargetItems = 30
	repeatPlan, repeatRun := f.startRun(t, repeatOptions)
	assert.True(t, repeatPlan.Activates)
	require.NoError(t, RunRegistration(context.Background(), repeatRun.Id, nil))
	repeatRun, err = model.GetFpRun(repeatRun.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusSucceeded, repeatRun.Status)
	repeat, err := model.GetFpBaseline(repeatRun.BaselineId)
	require.NoError(t, err)
	assert.Equal(t, model.FpBaselineStatusPartial, repeat.Status)
	var repeatReport CalibrationReport
	require.NoError(t, common.UnmarshalJsonStr(string(repeat.Calibration), &repeatReport))
	assert.Zero(t, repeatReport.Honest.PassRate)
	assert.Equal(t, repeatReport.Honest.Runs, repeatReport.Honest.Layers[judge.LayerFC].BelowAlpha, "every honest FC layer is valid and rejects")
	assert.Contains(t, repeatReport.Notes, "not_activated_honest_audits_never_pass")
	var repeatData BaselineData
	require.NoError(t, common.UnmarshalJsonStr(string(repeat.Data), &repeatData))
	require.NotNil(t, repeatData.KBF)
	assert.Positive(t, repeatData.KBF.KnownSkipped, "the repeated entries were recognized")
	repeatBatches, _, err := model.ListFpProbeBatches(model.FpProbeBatchFilter{BaselineID: repeat.Id, Layer: LayerKBF}, 0, 0)
	require.NoError(t, err)
	require.NotEmpty(t, repeatBatches)
	for _, b := range repeatBatches {
		stored, err := model.GetFpProbeBatchByBatchID(b.BatchId)
		require.NoError(t, err)
		content, err := OpenBatch(stored)
		require.NoError(t, err)
		items, err := content.KBFItems()
		require.NoError(t, err)
		for _, item := range items {
			assert.False(t, firstBank[item.Domain+"|"+item.Subject], "item %s of the earlier bank came back", item.Subject)
		}
	}
	active, err = model.GetActiveFpBaseline("model-a", SourceTypeOfficial)
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, baseline.Id, active.Id)

	// An empty FC answer is invalid, never the other category: registered
	// once more with L1 and FC only, the target answers blank after its
	// first 5 reference answers to each question, so only those 5 are
	// counted and the blank answers are invalid rows without a category.
	target.mu.Lock()
	target.generated = 0
	target.asks = nil
	target.mu.Unlock()
	target.fcAnswer, target.fcAnswerAfter = " ", f.settings.FCDerivationSamples+5
	blankOptions := f.options
	blankOptions.Layers = []string{LayerL1, LayerFC}
	_, blankRun := f.startRun(t, blankOptions)
	require.NoError(t, RunRegistration(context.Background(), blankRun.Id, nil))
	blankRun, err = model.GetFpRun(blankRun.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusSucceeded, blankRun.Status)
	blank, err := model.GetFpBaseline(blankRun.BaselineId)
	require.NoError(t, err)
	var blankData BaselineData
	require.NoError(t, common.UnmarshalJsonStr(string(blank.Data), &blankData))
	require.NotNil(t, blankData.FC)
	assert.Equal(t, FCEmptyRuleInvalid, blankData.FC.EmptyRule)
	require.NotEmpty(t, blankData.FC.Counts)
	for id, counts := range blankData.FC.Counts {
		assert.Equal(t, []int{3, 1, 1, 0}, counts, "question %s: red, blue, green and no other", id)
	}
	referenceRows, err := model.ListFpProbeResults(blankRun.Id, LayerFC, sourceFCReference)
	require.NoError(t, err)
	invalidRows := 0
	for _, row := range referenceRows {
		if !row.Valid {
			invalidRows++
			assert.Equal(t, [2]string{"", ""}, [2]string{row.AnswerNorm, row.Category}, "a blank answer has no category")
		}
	}
	assert.Equal(t, len(blankData.FC.Counts)*(f.settings.FCReferenceSamples-5), invalidRows)
}

// TestRegistrationKBFBudgetCountsActualFCCost checks the budget check of the
// KBF generation rounds when the plan overestimates the FC layer by far, as
// the plan of a reasoning source does: the fake target answers with 10
// output tokens where the plan expects a reasoning answer. With a cap below
// the FC estimate alone but above what the run actually costs, generation
// goes on past its second round to the target number of items, because the
// FC layer has already run and counts at its actual cost; the cap holds.
func TestRegistrationKBFBudgetCountsActualFCCost(t *testing.T) {
	f := newRegistrationFixture(t)
	f.settings.KBFMaxGenerationRounds = 8
	opts := f.options
	opts.FCQuestions, opts.KBFTargetItems, opts.MaxUSD = 16, 150, 1.5
	plan, run := f.startRun(t, opts)
	fcEstimate := 0.0
	for _, s := range plan.Steps {
		if strings.HasPrefix(s.Name, "fc_") {
			fcEstimate += s.CostUSD
		}
	}
	require.Greater(t, fcEstimate, opts.MaxUSD, "the FC estimate alone is above the cap")

	require.NoError(t, RunRegistration(context.Background(), run.Id, nil))
	done, err := model.GetFpRun(run.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusSucceeded, done.Status)
	assert.LessOrEqual(t, done.CostEstimate, opts.MaxUSD, "the run spends within the cap")
	assert.Less(t, done.CostEstimate, fcEstimate/4, "the whole run costs a fraction of the FC estimate")
	baseline, err := model.GetFpBaseline(done.BaselineId)
	require.NoError(t, err)
	var data BaselineData
	require.NoError(t, common.UnmarshalJsonStr(string(baseline.Data), &data))
	require.NotNil(t, data.KBF)
	assert.Equal(t, [2]any{"target", 150}, [2]any{data.KBF.Stopped, data.KBF.Items}, "generation is not stopped by the budget")
	assert.Greater(t, data.KBF.Rounds, 2)
	require.NotNil(t, data.FC)
	assert.Equal(t, 16, data.FC.Questions)
}

// TestRegistrationRefusals checks that a registration refuses to run what
// was not confirmed (a reference changed after the plan), stops at the
// confirmed budget, and that a panic while sending fails the run instead of
// the process; and that no reference a pending registration uses, target
// or discriminator, can be deleted.
func TestRegistrationRefusals(t *testing.T) {
	f := newRegistrationFixture(t)
	var message *common.Message

	_, changed := f.startRun(t, f.options)
	for _, id := range []int64{f.target.Id, f.disc.Id} {
		assert.ErrorIs(t, model.DeleteFpReference(id), model.ErrFpReferenceInUse, "reference %d", id)
	}
	f.target.PriceOutputPerM = 12
	require.NoError(t, model.SaveFpReference(f.target))
	err := RunRegistration(context.Background(), changed.Id, nil)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "The estimate has changed, please review it again", message.Key)
	got, err := model.GetFpRun(changed.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusFailed, got.Status)
	assert.Zero(t, f.sources["model-a"].calls.Load(), "nothing is sent for an unconfirmed plan")

	poor := f.options
	poor.MaxUSD = 0.05
	_, budget := f.startRun(t, poor)
	err = RunRegistration(context.Background(), budget.Id, nil)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "The registration budget of {{max}} USD is exhausted", message.Key)
	got, err = model.GetFpRun(budget.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusFailed, got.Status)
	assert.LessOrEqual(t, got.CostEstimate, 0.05)

	f.sources["model-a"].panicOn = "I am collecting short"
	fcOnly := f.options
	fcOnly.Layers = []string{LayerFC}
	_, panicked := f.startRun(t, fcOnly)
	err = RunRegistration(context.Background(), panicked.Id, nil)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "The registration stopped because of an internal error", message.Key)
	got, err = model.GetFpRun(panicked.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusFailed, got.Status)

	// A request the executor refuses itself, here a model name holding the
	// key (redacted on the way out), stops the run at once: no retry.
	srv, _ := upstreamStub(t, 200, "application/json", nil, fixtureOpenAIChat)
	_, refusal := stubExecutor(t, SourceTypeOfficial, VendorOpenAI, srv).Do(context.Background(),
		ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model " + testAPIKey, Messages: []ProbeMessage{{Role: RoleUser, Content: "Hi"}}})
	require.Error(t, refusal)
	source := f.sources["model-a"]
	source.panicOn, source.err = "", refusal
	_, refused := f.startRun(t, fcOnly)
	before := source.calls.Load()
	err = RunRegistration(context.Background(), refused.Id, nil)
	require.ErrorAs(t, err, &message)
	assert.Equal(t, "Model name {{model}} is invalid", message.Key)
	assert.Equal(t, before+1, source.calls.Load(), "a refused request is not retried")
	got, err = model.GetFpRun(refused.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpRunStatusFailed, got.Status)
	assert.NotContains(t, got.Error, testAPIKey)

	// An error text is stored cleaned of invalid UTF-8 and NUL bytes, which
	// MySQL and PostgreSQL refuse.
	require.NoError(t, model.UpdateFpRun(refused.Id, map[string]any{"error": "caf\xe9\x00!"}))
	got, err = model.GetFpRun(refused.Id)
	require.NoError(t, err)
	assert.Equal(t, "caf\uFFFD!", got.Error)
	require.NoError(t, model.DeleteFpReference(f.disc.Id), "no registration is pending or running any more")
}

// scriptedSource answers request n (from 0) with HTTP status(n, effort),
// a 4xx carrying code, and records the reasoning effort of every request.
type scriptedSource struct {
	status  func(n int, effort string) int
	code    string
	efforts []string
}

func (s *scriptedSource) Do(_ context.Context, req ProbeRequest) (ProbeResponse, error) {
	status := s.status(len(s.efforts), req.Params.ReasoningEffort)
	s.efforts = append(s.efforts, req.Params.ReasoningEffort)
	if status != http.StatusOK {
		return ProbeResponse{Status: status, Error: &UpstreamError{Status: status, Code: s.code}}, nil
	}
	return ProbeResponse{Status: status, Text: "42", FinishReason: FinishStop, Usage: fakeUsage(10, 2)}, nil
}

// TestRegistrationCallPolicy checks how a registration request is charged
// and budgeted and how rejections are handled: the reference's prices are
// the floor of the charge, a request that does not fit beside the ones in
// flight waits for them, the spending ceiling is written ahead of the
// spending, a passing or content-specific rejection never switches a
// discriminator to its own profile, and a source that keeps rejecting one
// kind of request stops the run instead of filtering every probe out.
func TestRegistrationCallPolicy(t *testing.T) {
	ref := &model.FpReference{Id: 2, ModelKey: "model-b", PriceInputPerM: 10, PriceOutputPerM: 30}
	million := fakeUsage(1_000_000, 1_000_000)
	cost := func(v float64) *float64 { return &v }
	charges := []struct {
		name string
		resp ProbeResponse
		err  error
		want float64
	}{
		{"usage at the reference's prices", ProbeResponse{Status: 200, Usage: million}, nil, 40},
		{"a router reporting only its fee", ProbeResponse{Status: 200, Usage: million, CostUSD: cost(0)}, nil, 40},
		{"a provider key billed beside the router", ProbeResponse{Status: 200, Usage: million, CostUSD: cost(2), UpstreamCostUSD: cost(45)}, nil, 47},
		{"no usage on a 2xx answer", ProbeResponse{Status: 200}, nil, 0.7},
		{"a dropped connection after the request was written", ProbeResponse{RequestSent: true}, io.EOF, 0.7},
		{"a request cancelled in flight", ProbeResponse{}, context.Canceled, 0.7},
		{"a request that never left", ProbeResponse{}, errors.New("dial tcp: connection refused"), 0},
		{"a rejection", ProbeResponse{Status: 400}, nil, 0},
	}
	for _, c := range charges {
		usd, _, _ := answerCost(ref, c.resp, c.err, 0.7)
		assert.InDelta(t, c.want, usd, 1e-12, c.name)
	}

	// The budget: a request that fits once the one in flight settles waits
	// for it; one that cannot fit even then stops the run.
	ctx := context.Background()
	var persisted []float64
	b := &registrationBudget{maxUSD: 2, persist: func(usd float64) error { persisted = append(persisted, usd); return nil }}
	require.NoError(t, b.reserve(ctx, 1.2))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	assert.ErrorIs(t, b.reserve(cancelled, 1.2), context.Canceled, "it waited instead of failing")
	b.settle(1.2, 0.5, 10, 10)
	require.NoError(t, b.reserve(ctx, 1.2))
	var message *common.Message
	require.ErrorAs(t, b.reserve(ctx, 1.6), &message)
	assert.Equal(t, "The registration budget of {{max}} USD is exhausted", message.Key)
	assert.Equal(t, []float64{1.2, 2}, persisted, "the ceiling is written before the spending reaches it")
	assert.Equal(t, 2.0, b.recorded())
	waiting := &registrationBudget{maxUSD: 2}
	require.NoError(t, waiting.reserve(ctx, 1.5))
	result := make(chan error, 1)
	go func() { result <- waiting.reserve(ctx, 1) }()
	for blocked := false; !blocked; runtime.Gosched() {
		waiting.mu.Lock()
		blocked = waiting.settled != nil
		waiting.mu.Unlock()
	}
	waiting.settle(1.5, 0.2, 0, 0)
	require.NoError(t, <-result, "the waiting request goes once the other settles")
	usd, _ := waiting.totals()
	assert.InDelta(t, 1.2, usd, 1e-12)

	// The rejection policy, on a discriminator that answers with the
	// target's effort "low" (own effort "none") and on the target itself.
	type probe struct {
		variant bool
		fatal   bool
	}
	rejectIf := func(reject bool) int {
		if reject {
			return http.StatusBadRequest
		}
		return http.StatusOK
	}
	cases := []struct {
		name        string
		substitutes bool
		code        string
		status      func(n int, effort string) int
		probes      []probe
		efforts     []string
		fallback    bool
	}{
		{name: "a passing rejection is asked again", substitutes: true, code: "content_policy",
			status: func(n int, _ string) int { return rejectIf(n == 0) },
			probes: []probe{{}}, efforts: []string{"low", "low"}},
		{name: "a refused parameter switches to the own profile", substitutes: true, code: "unsupported_value",
			status: func(_ int, effort string) int { return rejectIf(effort == "low") },
			probes: []probe{{}, {}}, efforts: []string{"low", "none", "none"}, fallback: true},
		{name: "a repeated rejection tries the own profile", substitutes: true,
			status: func(_ int, effort string) int { return rejectIf(effort == "low") },
			probes: []probe{{}}, efforts: []string{"low", "low", "none"}, fallback: true},
		{name: "probes rejected with both profiles are invalid until a third stops the run", substitutes: true, code: "content_policy",
			status: func(int, string) int { return 400 },
			probes: []probe{{}, {}, {fatal: true}}, efforts: slices.Repeat([]string{"low", "low", "none"}, 3)},
		{name: "a refused variant effort stops the run although audit answers came back", code: "unsupported_value",
			status:  func(_ int, effort string) int { return rejectIf(effort == "medium") },
			probes:  []probe{{}, {variant: true}, {variant: true}, {variant: true, fatal: true}},
			efforts: []string{"none", "medium", "medium", "medium"}},
		{name: "a source that stops serving a kind it answered stops the run", code: "content_policy",
			status: func(n int, _ string) int { return rejectIf(n > 0) },
			probes: append(slices.Repeat([]probe{{}}, 10), probe{fatal: true}), efforts: slices.Repeat([]string{"none"}, 11)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			exec := &scriptedSource{status: c.status, code: c.code}
			own := ReferenceProfile{Audit: ParamsProfile{ReasoningEffort: "none"}, Variant: ParamsProfile{ReasoningEffort: "medium"},
				Limits: OutputLimits{FC: 16, KBF: 16, Lineup: 16, Generation: 16}}
			answer := own
			answer.Audit.ReasoningEffort = "low"
			src := &referenceSource{key: "disc_2", ref: ref, exec: exec, protocol: ProtocolOpenAIChat, own: own, answer: answer,
				substitutes: c.substitutes, answered: map[string]bool{}, rejections: map[string]int{}}
			r := &registrationRun{ctx: ctx, run: &model.FpRun{Id: 1}, budget: &registrationBudget{maxUSD: 100},
				progress: RegistrationProgress{Current: "kbf_r01_discriminate", Settings: RegistrationSettings{Concurrency: 1, RequestTimeoutSeconds: 10, GenerationTimeoutSeconds: 10}}}
			for i, p := range c.probes {
				_, err := r.call(ctx, src.newCall("What?", limitKBF, p.variant, false))
				if !p.fatal {
					require.NoError(t, err, "probe %d", i)
					continue
				}
				require.ErrorAs(t, err, &message, "probe %d", i)
				assert.Equal(t, "Reference {{id}} rejected the request with HTTP {{status}}: {{message}}", message.Key)
			}
			assert.Equal(t, c.efforts, exec.efforts)
			assert.Equal(t, c.fallback, src.fallback)
		})
	}
}

// fakeLineupScriptTurns finds the number of user messages a LINEUP script
// prompt asks for; fakeLineupSession finds the session a user message of
// lineupPoolSource's scripts belongs to.
var (
	fakeLineupScriptTurns = regexp.MustCompile(`Write exactly (\d+) user messages`)
	fakeLineupSession     = regexp.MustCompile(`\(session (\d+)\)`)
)

// lineupPoolUser is user message i of session in lineupPoolSource's
// scripts, and lineupPoolReply its reply to user message turn.
func lineupPoolUser(session, i int) string {
	return fmt.Sprintf("Please help with part %d of this task (session %d).", i, session)
}

func lineupPoolReply(session, turn int) string {
	return fmt.Sprintf("Here is a short answer to part %d for session %d.", turn, session)
}

// lineupPoolSource is the reference of a LINEUP pool run. It numbers the
// sessions in the order their script prompts first arrive, answers a script
// prompt with a preamble and the numbered messages it asks for, and a
// rollout request with the reply to its last user message. Session 1's
// script never parses and session 2's only at the second request; session
// 3 always gets an empty reply to its second message, session 4 once to its
// first. From call failAfter on it answers 401 with an error message that
// echoes the request's first message. It records the output limit of the
// script and of the rollout requests, and counts the rollout requests whose
// conversation is not the session's so far.
type lineupPoolSource struct {
	failAfter atomic.Int64
	calls     atomic.Int64

	mu                  sync.Mutex
	sessions            map[string]int
	asks                map[string]int
	scriptMax, replyMax int
	badHistory          int
}

func (s *lineupPoolSource) Do(_ context.Context, req ProbeRequest) (ProbeResponse, error) {
	if fail := s.failAfter.Load(); s.calls.Add(1) >= fail && fail > 0 {
		return ProbeResponse{Status: 401, Error: &UpstreamError{Status: 401, Code: "invalid_api_key",
			Message: "Cannot answer: " + req.Messages[0].Content}}, nil
	}
	answer := func(text string) (ProbeResponse, error) {
		return ProbeResponse{Status: 200, Text: text, FinishReason: FinishStop, Usage: fakeUsage(60, 20)}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions, s.asks = map[string]int{}, map[string]int{}
	}
	first := req.Messages[0].Content
	if m := fakeLineupScriptTurns.FindStringSubmatch(first); m != nil && len(req.Messages) == 1 {
		s.scriptMax = max(s.scriptMax, req.MaxTokens)
		session, seen := s.sessions[first]
		if !seen {
			session = len(s.sessions)
			s.sessions[first] = session
		}
		s.asks[first]++
		if session == 1 || (session == 2 && s.asks[first] == 1) {
			return answer("Sure! Here is the conversation:\n- " + lineupPoolUser(session, 1))
		}
		n, _ := strconv.Atoi(m[1])
		var b strings.Builder
		b.WriteString("Here are the messages.\n\n")
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "%d. %s\n", i, lineupPoolUser(session, i))
		}
		return answer(b.String())
	}
	m := fakeLineupSession.FindStringSubmatch(first)
	if m == nil {
		return answer("?")
	}
	s.replyMax = max(s.replyMax, req.MaxTokens)
	session, _ := strconv.Atoi(m[1])
	turn := (len(req.Messages) + 1) / 2
	for i, message := range req.Messages {
		want := ProbeMessage{Role: RoleUser, Content: lineupPoolUser(session, i/2+1)}
		if i%2 == 1 {
			want = ProbeMessage{Role: RoleAssistant, Content: lineupPoolReply(session, i/2+1)}
		}
		if message != want {
			s.badHistory++
		}
	}
	key := fmt.Sprintf("%d/%d", session, turn)
	s.asks[key]++
	if (session == 3 && turn == 2) || (session == 4 && turn == 1 && s.asks[key] == 1) {
		return answer("")
	}
	return answer(lineupPoolReply(session, turn))
}

// emptyLineupSite is an audited side that answers its first LINEUP turn (the
// only probe sent with a conversation history) with an empty reply.
type emptyLineupSite struct {
	*fakeAuditSite
	emptied atomic.Bool
}

func (s *emptyLineupSite) Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	if len(req.Messages) >= 3 && s.emptied.CompareAndSwap(false, true) {
		s.calls.Add(1)
		return ProbeResponse{Status: 200, FinishReason: FinishStop, Usage: fakeUsage(40, 0)}, nil
	}
	return s.fakeAuditSite.Do(ctx, req)
}

// TestLineupPool checks the LINEUP session pool (dr §14, §21 item 14): the
// topics, the script prompt and its parser; the plan and its hash; a pool
// run through the registration task that drops a session whose script
// never parses and one whose rollout keeps failing, retries the others,
// keeps an upstream error message that echoes a session out of the run's
// error and the server log, resumes after a failure without repeating its
// committed chunk and seals draft LINEUP batches, storing no text outside
// them; root's spot check (approve; drop, which discards the draft and
// rebuilds it unreviewed, or not at all when too few sessions remain; the
// refusals) and the commit gate; the refusals of a changed reference or
// method. On the audit side, an invalid turn activates the spare, u comes
// from the run's seeded stream of the turn, and the scores and reply
// hashes are recorded, never a text.
func TestLineupPool(t *testing.T) {
	t.Run("topics and scripts", func(t *testing.T) {
		kinds := map[string]int{}
		seen := map[string]bool{}
		for _, topic := range probe.LineupTopics {
			kinds[topic.Kind+"/"+topic.Lang]++
			assert.True(t, probe.LineupTextAllowed(topic.Text, probe.LineupMaxUserRunes), topic.Text)
			assert.False(t, seen[topic.Text], "topic %q is listed once", topic.Text)
			seen[topic.Text] = true
		}
		want := map[string]int{}
		for _, kind := range []string{"coding", "writing", "translation", "explanation"} {
			want[kind+"/en"], want[kind+"/zh"] = 4, 4
		}
		assert.Equal(t, want, kinds, "four topics of each kind in each language")

		prompt := probe.LineupScriptPrompt("  Plan a   picnic ", 4, "zh")
		assert.Contains(t, prompt, "about this task: Plan a picnic.\n")
		assert.Contains(t, prompt, "Write exactly 4 user messages")
		assert.Contains(t, prompt, "in Simplified Chinese,")
		assert.Contains(t, prompt, "Output exactly 4 lines")
		clamped := probe.LineupScriptPrompt("Plan a picnic", 9, "fr")
		assert.Contains(t, clamped, "Write exactly 6 user messages")
		assert.Contains(t, clamped, "in English,", "an unknown language is English")
		assert.Contains(t, probe.LineupScriptPrompt("Plan a picnic", 1, "en"), "Write exactly 3 user messages")

		long := strings.Repeat("a", probe.LineupMaxUserRunes+1)
		cases := []struct {
			name, text string
			n          int
			want       []string
		}{
			{"numbered lines", "1. Hi there\n2. Make it shorter\n3. Thanks, now in French", 3, []string{"Hi there", "Make it shorter", "Thanks, now in French"}},
			{"preamble, quotes, bold and other markers", "Here you go:\n\n**1. Start a list**\n2、再短一点\n3: “Add a title”\n4) \"Explain the second line\"\nHope this helps!", 4,
				[]string{"Start a list", "再短一点", "Add a title", "Explain the second line"}},
			{"a space after the number", "1 Start\n2 Go on\n3 Stop here", 3, []string{"Start", "Go on", "Stop here"}},
			{"too few", "1. A\n2. B", 3, nil},
			{"too many", "1. A\n2. B\n3. C\n4. D", 3, nil},
			{"out of order", "1. A\n3. C\n2. B", 3, nil},
			{"repeated number", "1. A\n1. B\n2. C", 3, nil},
			{"sensitive term", "1. A\n2. Describe a gun\n3. C", 3, nil},
			{"too long", "1. A\n2. " + long + "\n3. C", 3, nil},
			{"blank message", "1. A\n2. \"\"\n3. C", 3, nil},
			{"control character", "1. A\n2. Tab\there\n3. C", 3, nil},
			{"no numbers", "Start a list\nMake it shorter\nThanks", 3, nil},
			{"n below the range", "1. A\n2. B", 2, nil},
			{"n above the range", "1. A\n2. B\n3. C\n4. D\n5. E\n6. F\n7. G", 7, nil},
		}
		for _, c := range cases {
			got, ok := probe.ParseLineupScript(c.text, c.n)
			assert.Equal(t, c.want != nil, ok, c.name)
			assert.Equal(t, c.want, got, c.name)
		}
	})

	t.Run("plan, run and review", func(t *testing.T) {
		f := newRegistrationFixture(t)
		src := &lineupPoolSource{}
		Configure(Deps{Seed: 11, NewExecutor: func(*model.FpReference) (ProbeExecutor, error) { return src, nil }})
		ctx := context.Background()
		getRun := func(id int64) *model.FpRun {
			run, err := model.GetFpRun(id)
			require.NoError(t, err)
			return run
		}

		// The plan: one script per session and one reply per user message
		// but the last, sessions of 3, 4, 5 and 6 turns in turn.
		opts := LineupPoolOptions{SessionsPerBatch: 8, Batches: 2}
		plan, err := PlanLineupPool(f.target, opts, &f.settings)
		require.NoError(t, err)
		again, err := PlanLineupPool(f.target, opts, &f.settings)
		require.NoError(t, err)
		assert.Equal(t, plan, again, "a plan is reproducible")
		assert.Len(t, plan.Hash, 64)
		assert.Equal(t, [4]any{f.target.Id, "model-a", "v1", 16}, [4]any{plan.ReferenceID, plan.ModelKey, plan.MethodVersion, plan.Sessions})
		assert.Equal(t, LineupPoolOptions{SessionsPerBatch: 8, Batches: 2, MaxUSD: f.settings.RegistrationMaxUSD}, plan.Options)
		assert.Equal(t, RegistrationSettings{Concurrency: 1, RequestTimeoutSeconds: 10, GenerationTimeoutSeconds: f.settings.GenerationTimeoutSeconds}, plan.Settings)
		require.Len(t, plan.Steps, 2)
		assert.Equal(t, [2]string{"lineup_script", "lineup_rollout"}, [2]string{plan.Steps[0].Name, plan.Steps[1].Name})
		assert.Equal(t, [3]int{16, 4 * (2 + 3 + 4 + 5), 72}, [3]int{plan.Steps[0].Requests, plan.Steps[1].Requests, plan.Requests})
		assert.Positive(t, plan.CostUSD)
		assert.InDelta(t, plan.Steps[0].CostUSD+plan.Steps[1].CostUSD, plan.CostUSD, 1e-12)
		defaults, err := PlanLineupPool(f.target, LineupPoolOptions{}, &f.settings)
		require.NoError(t, err)
		assert.Equal(t, LineupPoolOptions{SessionsPerBatch: f.settings.LineupSessionsPerBatch, Batches: f.settings.LineupBatches, MaxUSD: f.settings.RegistrationMaxUSD},
			defaults.Options, "zero options take the settings")
		assert.NotEqual(t, plan.Hash, defaults.Hash)

		bounds := "Registration option {{name}} must be between {{min}} and {{max}}"
		refusals := []struct {
			name string
			ref  *model.FpReference
			opts LineupPoolOptions
			key  string
			opt  string
		}{
			{"discriminator", f.disc, opts, "Discriminator reference {{id}} cannot be registered as a model", ""},
			{"fewer sessions than a batch needs", f.target, LineupPoolOptions{SessionsPerBatch: 7, Batches: 2}, bounds, "lineup_sessions_per_batch"},
			{"too many sessions", f.target, LineupPoolOptions{SessionsPerBatch: 201, Batches: 2}, bounds, "lineup_sessions_per_batch"},
			{"negative batches", f.target, LineupPoolOptions{SessionsPerBatch: 8, Batches: -1}, bounds, "lineup_batches"},
			{"too many batches", f.target, LineupPoolOptions{SessionsPerBatch: 8, Batches: 21}, bounds, "lineup_batches"},
			{"negative budget", f.target, LineupPoolOptions{SessionsPerBatch: 8, Batches: 2, MaxUSD: -1}, bounds, "max_usd"},
			{"NaN budget", f.target, LineupPoolOptions{SessionsPerBatch: 8, Batches: 2, MaxUSD: math.NaN()}, bounds, "max_usd"},
		}
		for _, c := range refusals {
			_, err := PlanLineupPool(c.ref, c.opts, &f.settings)
			key, params := fpMessageKey(t, err)
			assert.Equal(t, c.key, key, c.name)
			if c.opt != "" {
				assert.Equal(t, c.opt, params["name"], c.name)
			}
		}

		run, err := NewLineupPoolRun(f.target, plan)
		require.NoError(t, err)
		assert.Equal(t, [7]any{model.FpRunKindLineupPool, model.FpBudgetLineLineupPool, "model-a", f.target.Id, "v1", model.FpRunStatusPending, model.FpLogIndexNone},
			[7]any{run.Kind, run.BudgetLine, run.ModelKey, run.ReferenceId, run.MethodVersion, run.Status, run.LogIndex})
		require.NoError(t, model.CreateFpRun(run))

		// The reference stops answering in the second chunk. The first chunk
		// of 8 sessions took 36 requests: 8 scripts, 2 more for session 1's
		// and 1 for session 2's; 25 replies, the 2+4+5+2+3+4+5 of sessions
		// 0 and 2 to 7, one less for session 3 (one reply and 3 failed ones
		// instead of 5) and one more for session 4 (a failed first reply).
		// Its error message echoes the session, so only the error code is
		// kept in the run's error and the server log (dr §19).
		serverLog := captureServerLog(t)
		src.failAfter.Store(40)
		err = RunRegistration(ctx, run.Id, nil)
		key, params := fpMessageKey(t, err)
		assert.Equal(t, [2]any{"Reference {{id}} rejected the request with HTTP {{status}}: {{message}}", "invalid_api_key"},
			[2]any{key, params["message"]})
		failed := getRun(run.Id)
		assert.Equal(t, model.FpRunStatusFailed, failed.Status)
		assert.Contains(t, failed.Error, "invalid_api_key")
		for _, text := range []string{failed.Error, serverLog.String()} {
			assert.NotContains(t, text, "Cannot answer")
			assert.NotContains(t, text, "Please help")
		}
		var progress RegistrationProgress
		require.NoError(t, common.UnmarshalJsonStr(failed.Progress, &progress))
		assert.Equal(t, []string{stepLineupPlan, "lineup_g001"}, progress.Completed)
		assert.Equal(t, 36, progress.Requests)
		var lineupBatches int64
		require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("layer = ?", LayerLineup).Count(&lineupBatches).Error)
		assert.Zero(t, lineupBatches, "no batch before the last step")

		// The resumed run makes the second chunk's 8 scripts and 28 replies
		// only.
		src.failAfter.Store(0)
		before := src.calls.Load()
		var reports [][2]int
		require.NoError(t, RunRegistration(ctx, run.Id, func(done, total int) { reports = append(reports, [2]int{done, total}) }))
		assert.Equal(t, int64(8+28), src.calls.Load()-before, "the resumed run did not repeat the committed chunk")
		done := getRun(run.Id)
		assert.Equal(t, model.FpRunStatusSucceeded, done.Status)
		assert.Empty(t, done.Error)
		require.NoError(t, common.UnmarshalJsonStr(done.Progress, &progress))
		assert.Equal(t, []string{stepLineupPlan, "lineup_g001", "lineup_g002", stepLineupBatches}, progress.Completed)
		assert.Equal(t, 72, progress.Requests)
		require.NotEmpty(t, reports)
		assert.Equal(t, [2]int{72, 72}, reports[len(reports)-1], "progress reaches 100 percent at the end")
		assert.Positive(t, done.CostEstimate)
		assert.LessOrEqual(t, done.CostEstimate, plan.MaxUSD)
		assert.Positive(t, done.TokensUsed)
		assert.True(t, strings.HasPrefix(string(done.LayerResults), "fpenc:v1:"), "the working state holds the sessions and is sealed")
		var batchIDs []string
		require.NoError(t, common.UnmarshalJsonStr(string(done.BatchIds), &batchIDs))
		require.Len(t, batchIDs, 2)
		for _, text := range []string{done.Progress, string(done.BatchIds), string(done.LayerResults)} {
			assert.NotContains(t, text, "Please help")
			assert.NotContains(t, text, "short answer")
		}
		// Scripts are generation requests, replies answers of the LINEUP
		// limit: each with its own output limit (and the timeout of its
		// kind).
		profile, err := ReferenceProfileOf(f.target)
		require.NoError(t, err)
		assert.Equal(t, [2]int{profile.Limits.Generation, profile.Limits.Lineup}, [2]int{src.scriptMax, src.replyMax})
		assert.Zero(t, src.badHistory, "every reply was asked with the session's conversation so far")
		require.NoError(t, RunRegistration(ctx, run.Id, nil), "a succeeded run is left alone")
		assert.Equal(t, before+8+28, src.calls.Load())

		plain, err := Open(string(done.LayerResults))
		require.NoError(t, err)
		var state registrationState
		require.NoError(t, common.Unmarshal(plain, &state))
		require.NotNil(t, state.Lineup)
		require.Len(t, state.Lineup.Sessions, 16)
		langs := map[string]string{}
		for _, topic := range probe.LineupTopics {
			langs[topic.Text] = topic.Lang
		}
		dropped, topics := map[int]string{}, map[string]bool{}
		for i, s := range state.Lineup.Sessions {
			assert.Equal(t, lineupSessionTurns(i), s.Turns, "session %d", i)
			assert.Equal(t, langs[s.Topic], s.Lang, "session %d has a topic of the list in its language", i)
			assert.False(t, topics[s.Topic], "session %d has a topic of its own", i)
			topics[s.Topic] = true
			if s.Dropped != "" {
				dropped[i] = s.Dropped
			}
		}
		assert.Equal(t, map[int]string{1: lineupDroppedScript, 3: lineupDroppedRollout}, dropped)

		// The probe results hold the counts of every committed request and
		// no text: 19 scripts (15 parsed) and 53 replies, 4 of them empty.
		rows, err := model.ListFpProbeResults(run.Id, LayerLineup, "")
		require.NoError(t, err)
		results := map[string][2]int{}
		for _, row := range rows {
			c := results[row.Source]
			c[0]++
			if row.Valid {
				c[1]++
			}
			results[row.Source] = c
			assert.NotContains(t, row.AnswerNorm+row.Category+row.Envelope, "session")
		}
		assert.Equal(t, map[string][2]int{sourceLineupScript: {19, 15}, sourceLineupRollout: {53, 49}}, results)

		// The batches: the 14 complete sessions in order, 8 and 6, each turn
		// the script's message with the reference's reply, the last reply
		// empty; sealed and matching their Merkle roots (OpenBatch).
		contents := map[string][]LineupSession{}
		var kept []int
		for i, id := range batchIDs {
			row := batchByID(t, id)
			assert.Equal(t, [5]any{LayerLineup, "model-a", model.FpBatchStatusDraft, int64(0), int64(0)},
				[5]any{row.Layer, row.ModelKey, row.Status, row.ReviewedAt, row.BaselineId}, "batch %d", i)
			assert.NotContains(t, string(row.Content), "Please help", "the batch is sealed")
			content, err := OpenBatch(row)
			require.NoError(t, err)
			assert.Equal(t, "v1", content.MethodVersion)
			sessions, err := content.LineupSessions()
			require.NoError(t, err)
			assert.Len(t, sessions, []int{8, 6}[i])
			contents[id] = sessions
			for _, s := range sessions {
				m := fakeLineupSession.FindStringSubmatch(s.Turns[0].User)
				require.NotNil(t, m)
				n, _ := strconv.Atoi(m[1])
				kept = append(kept, n)
				assert.Equal(t, state.Lineup.Sessions[n].ID, s.ID)
				require.Len(t, s.Turns, lineupSessionTurns(n))
				for turn, tt := range s.Turns {
					reply := ""
					if turn < len(s.Turns)-1 {
						reply = lineupPoolReply(n, turn+1)
					}
					assert.Equal(t, LineupTurn{User: lineupPoolUser(n, turn+1), Assistant: reply}, tt, "session %d turn %d", n, turn+1)
				}
			}
		}
		assert.Equal(t, []int{0, 2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, kept, "sessions 1 and 3 were dropped, 2 and 4 retried")

		// Root's spot check.
		a, b := batchIDs[0], batchIDs[1]
		review, err := GetLineupReview(a)
		require.NoError(t, err)
		assert.Equal(t, LineupReview{BatchID: a, ModelKey: "model-a", CreatedAt: batchByID(t, a).CreatedAt, Sessions: contents[a]}, *review)
		eligible := func(id string) string {
			t.Helper()
			_, ok, reason, err := CommitEligible(model.DB, batchByID(t, id))
			require.NoError(t, err)
			assert.False(t, ok)
			return reason
		}
		assert.Equal(t, CommitReasonNotReviewed, eligible(a), "an unreviewed LINEUP batch is never committed")

		fcRow, _, err := BuildBatch("model-a", "v1", []probe.FCQuestion{{ID: "q1", Prompt: "Pick a colour. One word only.", Categories: []string{"red", "blue"}, Separate: 1}})
		require.NoError(t, err)
		require.NoError(t, model.CreateFpProbeBatch(model.DB, fcRow))
		notReview := "Probe batch {{batch_id}} is not a LINEUP batch awaiting review"
		for name, id := range map[string]string{"an FC batch": fcRow.BatchId, "an unknown batch": "0123456789abcdef0123456789abcdef", "a trailing space": a + " "} {
			_, err := GetLineupReview(id)
			key, params := fpMessageKey(t, err)
			assert.Equal(t, [2]any{notReview, id}, [2]any{key, params["batch_id"]}, name)
			_, err = ReviewLineupBatch(id, LineupReviewDecision{Approve: true}, 7)
			key, _ = fpMessageKey(t, err)
			assert.Equal(t, notReview, key, name)
		}
		for name, decision := range map[string]LineupReviewDecision{
			"neither":         {},
			"both":            {Approve: true, Drop: []string{contents[a][0].ID}},
			"unknown session": {Drop: []string{"0123456789abcdef"}},
		} {
			_, err := ReviewLineupBatch(a, decision, 7)
			key, _ := fpMessageKey(t, err)
			assert.Equal(t, "Invalid parameters", key, name)
		}
		assert.Equal(t, [2]any{model.FpBatchStatusDraft, int64(0)}, [2]any{batchByID(t, a).Status, batchByID(t, a).ReviewedAt}, "a refused decision changes nothing")

		rebuilt, err := ReviewLineupBatch(a, LineupReviewDecision{Approve: true}, 7)
		require.NoError(t, err)
		assert.Empty(t, rebuilt)
		approved := batchByID(t, a)
		assert.Equal(t, [3]any{model.FpBatchStatusDraft, 7, approved.BatchId}, [3]any{approved.Status, approved.ReviewedBy, a})
		assert.Positive(t, approved.ReviewedAt)
		_, err = ReviewLineupBatch(a, LineupReviewDecision{Approve: true}, 7)
		key, _ = fpMessageKey(t, err)
		assert.Equal(t, notReview, key, "a batch is reviewed once")
		_, err = GetLineupReview(a)
		key, _ = fpMessageKey(t, err)
		assert.Equal(t, notReview, key)
		assert.Equal(t, CommitReasonNoAuditBaseline, eligible(a), "a reviewed batch waits for the model's logged audit baseline")

		// Dropping a session discards the draft (its row stays) and rebuilds
		// the rest under a new id and nonce, unreviewed.
		oldContent, err := OpenBatch(batchByID(t, b))
		require.NoError(t, err)
		rebuilt, err = ReviewLineupBatch(b, LineupReviewDecision{Drop: []string{contents[b][0].ID}}, 7)
		require.NoError(t, err)
		require.NotEmpty(t, rebuilt)
		assert.NotEqual(t, b, rebuilt)
		assert.Equal(t, model.FpBatchStatusDiscarded, batchByID(t, b).Status)
		fresh := batchByID(t, rebuilt)
		assert.Equal(t, [6]any{LayerLineup, "model-a", model.FpBatchStatusDraft, int64(0), 0, 5},
			[6]any{fresh.Layer, fresh.ModelKey, fresh.Status, fresh.ReviewedAt, fresh.ReviewedBy, fresh.ItemCount})
		freshContent, err := OpenBatch(fresh)
		require.NoError(t, err)
		assert.NotEqual(t, oldContent.Nonce, freshContent.Nonce)
		assert.Equal(t, oldContent.MethodVersion, freshContent.MethodVersion)
		sessions, err := freshContent.LineupSessions()
		require.NoError(t, err)
		assert.Equal(t, contents[b][1:], sessions)
		assert.Equal(t, CommitReasonNotReviewed, eligible(rebuilt))
		_, err = GetLineupReview(b)
		key, _ = fpMessageKey(t, err)
		assert.Equal(t, notReview, key, "a discarded batch is not reviewed")

		// One more leaves 4 sessions, fewer than an audit draws (4 turns and
		// a spare): the draft is discarded and nothing is rebuilt.
		rebuilt, err = ReviewLineupBatch(rebuilt, LineupReviewDecision{Drop: []string{contents[b][1].ID}}, 7)
		require.NoError(t, err)
		assert.Empty(t, rebuilt)
		var statuses []string
		require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("layer = ?", LayerLineup).Order("id").Pluck("status", &statuses).Error)
		assert.Equal(t, []string{model.FpBatchStatusDraft, model.FpBatchStatusDiscarded, model.FpBatchStatusDiscarded}, statuses)

		// A run whose reference changed after its plan was confirmed sends
		// nothing; under a method without an audit suite nothing is planned
		// and a confirmed plan is stale.
		plan, err = PlanLineupPool(f.target, opts, &f.settings)
		require.NoError(t, err)
		stale, err := NewLineupPoolRun(f.target, plan)
		require.NoError(t, err)
		require.NoError(t, model.CreateFpRun(stale))
		require.NoError(t, model.DB.Model(&model.FpReference{}).Where("id = ?", f.target.Id).Update("price_output_per_m", 12).Error)
		before = src.calls.Load()
		err = RunRegistration(ctx, stale.Id, nil)
		key, _ = fpMessageKey(t, err)
		assert.Equal(t, "The estimate has changed, please review it again", key)
		assert.Equal(t, model.FpRunStatusFailed, getRun(stale.Id).Status)
		assert.Equal(t, before, src.calls.Load(), "nothing was sent")

		noAudit := CurrentMethodDefinition(&f.settings)
		noAudit.Suite.Audit = nil
		_, err = ActivateMethod(noAudit, CurrentDeps().Now().Unix())
		require.NoError(t, err)
		_, err = PlanLineupPool(f.target, opts, &f.settings)
		key, _ = fpMessageKey(t, err)
		assert.Equal(t, errNoAuditSuite, key)
		_, err = NewLineupPoolRun(f.target, plan)
		key, _ = fpMessageKey(t, err)
		assert.Equal(t, "The estimate has changed, please review it again", key)
	})

	t.Run("audit turns", func(t *testing.T) {
		rt := newAuditRunTest(t)
		site := &emptyLineupSite{fakeAuditSite: rt.site}
		previous := newAuditedExecutor
		newAuditedExecutor = func(*model.FpAuditAccount, *operation_setting.FingerprintSetting, Deps, ClientProfile) (auditedExecutor, E2ETarget, error) {
			return site, E2ETarget{Origin: "https://api.example.com"}, nil
		}
		t.Cleanup(func() { newAuditedExecutor = previous })
		created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		run := rt.run(t, created.Id)
		assert.Equal(t, model.FpRunStatusSucceeded, run.Status)
		require.True(t, site.emptied.Load())

		record := rt.record(t, run)
		require.NotNil(t, record.Lineup)
		require.Len(t, record.Lineup.Turns, 5, "four turns and the spare")
		seed, err := strconv.ParseUint(record.Seed, 16, 64)
		require.NoError(t, err)
		sum := sha256.Sum256([]byte(fakeLineupReply))
		replyHash := hex.EncodeToString(sum[:])
		valid := map[int]float64{}
		for _, turn := range record.Lineup.Turns {
			if !turn.Valid {
				assert.Equal(t, AnswerInvalidEmpty, turn.Reason)
				assert.Empty(t, turn.Scores)
				assert.Empty(t, turn.ReplySHA256)
				continue
			}
			require.Len(t, turn.Scores, 5)
			assert.Equal(t, probe.LineupU(turn.Scores, 0, AuditStream(seed, "lineup", turn.Seq)), turn.U, "turn %d: u comes from the run's stream of the turn", turn.Seq)
			assert.Equal(t, slices.Repeat([]string{replyHash}, 5), turn.ReplySHA256, "the audited reply and the 4 references'")
			valid[turn.Seq] = turn.U
		}
		assert.Len(t, valid, 4)
		assert.Equal(t, [2]int{4, 1}, [2]int{record.Lineup.Result.K, record.Lineup.Result.Invalid})
		assert.Equal(t, int64(4*4), rt.ref.calls.Load(), "an invalid turn makes no reference call")
		assert.NotContains(t, string(run.LayerResults), "garden plan", "no reply text is stored")

		requests, err := model.ListFpRunRequests(run.Id)
		require.NoError(t, err)
		// The spare, planned conditional, was activated (made an ordinary
		// row) and sent; without the invalid turn it is not (TestAuditRunEndToEnd).
		turns := 0
		for _, r := range requests {
			if r.ParentSeq == 0 && r.Layer == LayerLineup {
				turns++
				assert.False(t, r.Conditional, "row %d", r.Seq)
				assert.Equal(t, model.FpRunRequestStatusAnswered, r.Status, "row %d", r.Seq)
			}
		}
		assert.Equal(t, 5, turns)
		results, err := model.ListFpProbeResults(run.Id, LayerLineup, "")
		require.NoError(t, err)
		ranks := map[int]float64{}
		for _, r := range results {
			if r.Valid {
				ranks[r.RequestIdx] = r.RankU
			}
		}
		assert.Equal(t, valid, ranks, "each valid turn's result keeps its u")
	})
}

// TestDeriveBaselineFCEmptyInvalid derives, without any upstream request, a
// baseline whose FC layer treats empty answers as invalid from one
// registered under the legacy rule, which counted them in the other
// category (dr §15, §21 item 13): the registration answered every seventh
// FC ask blank, and its baseline and answers are rewritten as the legacy
// rule left them. The derivation drops the blanks from the counts, the
// layouts and the sample count, so it gives back what the registration
// computed under the invalid rule, keeps the question ids under new batch
// ids that carry the new baseline's id, discards the old drafts (their rows
// stay), makes the new baseline active and the old one superseded, keeps
// its drift check, and calibrates it again (not the legacy report). It is
// refused for a logged baseline, a batch that is no longer a draft, a
// created transparency log, a baseline that is not active or stale or has
// no FC layer, a method without an audit suite and one that does not treat
// empty FC answers as invalid. A stale baseline is derived stale. After
// genesis the derived baseline's new FC drafts and the KBF drafts it lists
// can be committed under it.
func TestDeriveBaselineFCEmptyInvalid(t *testing.T) {
	f := newRegistrationFixture(t)
	f.sources["model-a"].fcBlankEvery = 7
	opts := f.options
	opts.Layers = []string{LayerL1, LayerKBF, LayerFC}
	_, run := f.startRun(t, opts)
	require.NoError(t, RunRegistration(context.Background(), run.Id, nil))
	run, err := model.GetFpRun(run.Id)
	require.NoError(t, err)
	original, err := model.GetFpBaseline(run.BaselineId)
	require.NoError(t, err)
	require.Equal(t, model.FpBaselineStatusActive, original.Status)
	var registered BaselineData
	require.NoError(t, common.UnmarshalJsonStr(string(original.Data), &registered))
	require.NotNil(t, registered.FC)
	require.NotNil(t, registered.KBF)
	assert.Equal(t, FCEmptyRuleInvalid, registered.FC.EmptyRule)
	var questions [][]probe.FCQuestion
	for _, id := range registered.FC.BatchIDs {
		content, err := OpenBatch(batchByID(t, id))
		require.NoError(t, err)
		qs, err := content.FCQuestions()
		require.NoError(t, err)
		questions = append(questions, qs)
	}
	require.NotEmpty(t, questions)

	// The legacy rule: the blank answers valid, in the other category, and
	// counted in the reference row; no rule stated; the sample count with
	// them. Each of the 8 questions had 2 blank derivation answers (asks 7
	// and 14), 3 blank reference answers (21, 28, 35) and 3 blank holdout
	// answers (42, 49, 56).
	rows, err := model.ListFpProbeResults(run.Id, LayerFC, "")
	require.NoError(t, err)
	legacyCounts := map[string][]int{}
	for id, counts := range registered.FC.Counts {
		legacyCounts[id] = slices.Clone(counts)
	}
	blanks := 0
	for _, row := range rows {
		if row.Valid || row.AnswerNorm != "" || !isTargetAuditAnswer(row) {
			continue
		}
		blanks++
		if counts, ok := legacyCounts[row.ProbeId]; ok && row.Source == sourceFCReference {
			counts[len(counts)-1]++
		}
		require.NoError(t, model.DB.Model(&model.FpProbeResult{}).Where("id = ?", row.Id).
			Updates(map[string]any{"valid": true, "category": probe.FCOther}).Error)
	}
	assert.Equal(t, 8*(2+3+3), blanks)
	legacy := registered
	legacyFC := *registered.FC
	legacyFC.EmptyRule, legacyFC.Counts = "", legacyCounts
	legacy.FC = &legacyFC
	legacyText, err := common.Marshal(legacy)
	require.NoError(t, err)
	require.NotContains(t, string(legacyText), "empty_rule")
	// The legacy calibration is a report the derivation cannot reproduce,
	// and a passed drift check verified the baseline.
	var registrationReport CalibrationReport
	require.NoError(t, common.UnmarshalJsonStr(string(original.Calibration), &registrationReport))
	legacyReport := CalibrationReport{MethodVersion: "v1", BaselineID: original.Id, Honest: CalibrationScenario{Scenario: "honest", Runs: 1}}
	legacyCalibration, err := common.Marshal(legacyReport)
	require.NoError(t, err)
	verifiedAt, driftRunID := original.CapturedAt+3600, int64(4242)
	require.NoError(t, model.UpdateFpBaseline(original.Id, map[string]any{"data": model.LongText(legacyText), "sample_count": original.SampleCount + blanks,
		"calibration": model.LongText(legacyCalibration), "verified_at": verifiedAt, "drift_run_id": driftRunID}))

	// From here on no upstream may be called.
	deps := *configuredDeps.Load()
	executors := 0
	deps.NewExecutor = func(*model.FpReference) (ProbeExecutor, error) {
		executors++
		return nil, errors.New("no upstream request is allowed")
	}
	Configure(deps)
	sent := f.sources["model-a"].calls.Load() + f.sources["model-b"].calls.Load()

	notDerivable := "Baseline {{id}} cannot be derived: it has been published or its batches are no longer drafts"
	noFC := "Baseline {{id}} cannot be derived: only an active or stale baseline with an FC fingerprint can"
	setBaseline := func(fields map[string]any) func() {
		return func() { require.NoError(t, model.UpdateFpBaseline(original.Id, fields)) }
	}
	setBatch := func(status string) func() {
		return func() {
			require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("batch_id = ?", registered.FC.BatchIDs[0]).Update("status", status).Error)
		}
	}
	noFCData := legacy
	noFCData.FC = nil
	noFCText, err := common.Marshal(noFCData)
	require.NoError(t, err)
	refusals := []struct {
		name         string
		change, undo func()
		key          string
	}{
		{"logged", setBaseline(map[string]any{"log_index": int64(3)}), setBaseline(map[string]any{"log_index": model.FpLogIndexNone}), notDerivable},
		{"a published FC batch", setBatch(model.FpBatchStatusCommitted), setBatch(model.FpBatchStatusDraft), notDerivable},
		{"the transparency log exists", func() {
			require.NoError(t, model.DB.Create(&model.FpLogState{Id: model.FpLogStateID, Origin: "example.com/log"}).Error)
		}, func() {
			require.NoError(t, model.DB.Delete(&model.FpLogState{}, model.FpLogStateID).Error)
		}, notDerivable},
		{"superseded", setBaseline(map[string]any{"status": model.FpBaselineStatusSuperseded}), setBaseline(map[string]any{"status": model.FpBaselineStatusActive}), noFC},
		{"building", setBaseline(map[string]any{"status": model.FpBaselineStatusBuilding}), setBaseline(map[string]any{"status": model.FpBaselineStatusActive}), noFC},
		{"no FC layer", setBaseline(map[string]any{"data": model.LongText(noFCText)}), setBaseline(map[string]any{"data": model.LongText(legacyText)}), noFC},
		{"no audit suite", func() {
			noAudit := CurrentMethodDefinition(&f.settings)
			noAudit.Suite.Audit = nil
			_, err := ActivateMethod(noAudit, CurrentDeps().Now().Unix())
			require.NoError(t, err)
		}, func() {
			_, err := ActivateMethod(CurrentMethodDefinition(&f.settings), CurrentDeps().Now().Unix())
			require.NoError(t, err)
		}, errNoAuditSuite},
		{"empty FC answers are not invalid", func() {
			other := CurrentMethodDefinition(&f.settings)
			other.Suite.Audit.FC.EmptyAnswer = "other"
			_, err := ActivateMethod(other, CurrentDeps().Now().Unix())
			require.NoError(t, err)
		}, func() {
			_, err := ActivateMethod(CurrentMethodDefinition(&f.settings), CurrentDeps().Now().Unix())
			require.NoError(t, err)
		}, errMethodEmptyRule},
	}
	for _, c := range refusals {
		c.change()
		_, err := DeriveBaselineFCEmptyInvalid(context.Background(), original.Id)
		key, _ := fpMessageKey(t, err)
		assert.Equal(t, c.key, key, c.name)
		c.undo()
	}
	var baselines int64
	require.NoError(t, model.DB.Model(&model.FpBaseline{}).Count(&baselines).Error)
	assert.Equal(t, int64(1), baselines, "a refusal creates nothing")
	active, err := model.GetActiveFpMethodVersion()
	require.NoError(t, err)
	require.NotEqual(t, "v1", active.Version, "the method was activated again under a new version")

	derivedID, err := DeriveBaselineFCEmptyInvalid(context.Background(), original.Id)
	require.NoError(t, err)
	assert.Zero(t, executors, "no executor was built")
	assert.Equal(t, sent, f.sources["model-a"].calls.Load()+f.sources["model-b"].calls.Load(), "no upstream request")

	old, err := model.GetFpBaseline(original.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpBaselineStatusSuperseded, old.Status)
	assert.Equal(t, string(legacyText), string(old.Data), "the old baseline is left as it was")
	derived, err := model.GetFpBaseline(derivedID)
	require.NoError(t, err)
	assert.Equal(t, [8]any{model.FpBaselineStatusActive, "model-a", original.ReferenceId, original.SourceType, original.CapturedAt, original.RegistrationRunId, original.SampleCount, active.Version},
		[8]any{derived.Status, derived.ModelKey, derived.ReferenceId, derived.SourceType, derived.CapturedAt, derived.RegistrationRunId, derived.SampleCount, derived.MethodVersion},
		"the blanks leave the sample count")
	assert.Equal(t, [5]any{model.FpLogIndexNone, verifiedAt, driftRunID, int64(0), ""},
		[5]any{derived.LogIndex, derived.VerifiedAt, derived.DriftRunId, derived.StaleAt, derived.StaleReason}, "the drift check carries over")

	var got struct {
		BaselineData
		Derivation *BaselineDerivation `json:"derivation"`
	}
	require.NoError(t, common.UnmarshalJsonStr(string(derived.Data), &got))
	assert.Equal(t, &BaselineDerivation{FromBaselineID: original.Id, Rule: FCEmptyInvalidRule, At: derived.CreatedAt}, got.Derivation)
	assert.Equal(t, [4]any{registered.L1, registered.KBF, registered.Discriminators, registered.MethodVersion},
		[4]any{got.L1, got.KBF, got.Discriminators, got.MethodVersion}, "everything but the FC layer is copied")
	fc := got.FC
	require.NotNil(t, fc)
	assert.Equal(t, FCEmptyRuleInvalid, fc.EmptyRule)
	assert.Equal(t, registered.FC.Counts, fc.Counts, "the counts without the blanks")
	assert.NotEqual(t, legacyCounts, fc.Counts)
	assert.Equal(t, [6]int{registered.FC.Questions, registered.FC.Dropped, registered.FC.DerivationSamples, registered.FC.ReferenceSamples, registered.FC.HoldoutSamples, registered.FC.SubstituteSamples},
		[6]int{fc.Questions, fc.Dropped, fc.DerivationSamples, fc.ReferenceSamples, fc.HoldoutSamples, fc.SubstituteSamples})
	require.Len(t, fc.BatchIDs, len(registered.FC.BatchIDs))
	for i, id := range fc.BatchIDs {
		assert.NotEqual(t, registered.FC.BatchIDs[i], id)
		row := batchByID(t, id)
		assert.Equal(t, [4]any{LayerFC, "model-a", model.FpBatchStatusDraft, derivedID}, [4]any{row.Layer, row.ModelKey, row.Status, row.BaselineId})
		content, err := OpenBatch(row)
		require.NoError(t, err)
		qs, err := content.FCQuestions()
		require.NoError(t, err)
		assert.Equal(t, questions[i], qs, "the same questions with the layouts the registration derived without the blanks")
		_, _, reason, err := CommitEligible(model.DB, row)
		require.NoError(t, err)
		assert.Equal(t, CommitReasonBaselineNotLogged, reason, "listed by the derived baseline")
		discarded := batchByID(t, registered.FC.BatchIDs[i])
		assert.Equal(t, [2]any{model.FpBatchStatusDiscarded, original.Id}, [2]any{discarded.Status, discarded.BaselineId}, "the old draft is discarded, its row kept")
	}
	for _, id := range registered.KBF.BatchIDs {
		row := batchByID(t, id)
		assert.Equal(t, [2]any{model.FpBatchStatusDraft, original.Id}, [2]any{row.Status, row.BaselineId}, "the KBF batches are untouched")
		_, _, reason, err := CommitEligible(model.DB, row)
		require.NoError(t, err)
		assert.Equal(t, CommitReasonBaselineNotLogged, reason, "the derived baseline lists the KBF batches")
	}

	// The calibration ran again from the stored answers: with the blanks
	// invalid again it is the registration's, not the legacy report.
	var after CalibrationReport
	require.NoError(t, common.UnmarshalJsonStr(string(derived.Calibration), &after))
	assert.Equal(t, [2]any{derivedID, active.Version}, [2]any{after.BaselineID, after.MethodVersion})
	assert.Equal(t, registrationReport.Honest, after.Honest)
	assert.Equal(t, registrationReport.Substitution, after.Substitution)
	assert.NotEqual(t, legacyReport.Honest, after.Honest)
	assert.Positive(t, after.Honest.PassRate)
	originalEvals, err := model.ListFpEvalResults(original.Id)
	require.NoError(t, err)
	derivedEvals, err := model.ListFpEvalResults(derivedID)
	require.NoError(t, err)
	require.Len(t, derivedEvals, len(originalEvals))
	for i, e := range derivedEvals {
		assert.Equal(t, [4]any{originalEvals[i].Scenario, originalEvals[i].N, active.Version, derivedID}, [4]any{e.Scenario, e.N, e.MethodVersion, e.BaselineId})
	}
	_, err = DeriveBaselineFCEmptyInvalid(context.Background(), original.Id)
	key, _ := fpMessageKey(t, err)
	assert.Equal(t, noFC, key, "the superseded baseline is not derived again")

	// A stale baseline is derived stale, with its drift state, until a
	// confirmed re-registration (binding decision 4); one already under
	// the invalid rule does not lose its empty answers from the sample
	// count a second time.
	staleAt := verifiedAt + 3600
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		staled, err := model.MarkFpBaselineStaleTx(tx, derivedID, model.FpBaselineStaleReasonDriftReject, staleAt)
		assert.True(t, staled)
		return err
	}))
	againID, err := DeriveBaselineFCEmptyInvalid(context.Background(), derivedID)
	require.NoError(t, err)
	again, err := model.GetFpBaseline(againID)
	require.NoError(t, err)
	assert.Equal(t, [6]any{model.FpBaselineStatusStale, staleAt, model.FpBaselineStaleReasonDriftReject, verifiedAt, driftRunID, derived.SampleCount},
		[6]any{again.Status, again.StaleAt, again.StaleReason, again.VerifiedAt, again.DriftRunId, again.SampleCount})
	superseded, err := model.GetFpBaseline(derivedID)
	require.NoError(t, err)
	assert.Equal(t, model.FpBaselineStatusSuperseded, superseded.Status)
	var againData BaselineData
	require.NoError(t, common.UnmarshalJsonStr(string(again.Data), &againData))
	require.NotNil(t, againData.FC)
	assert.Equal(t, [3]any{registered.FC.Counts, registered.KBF.BatchIDs, registered.MethodVersion},
		[3]any{againData.FC.Counts, againData.KBF.BatchIDs, againData.MethodVersion})

	// Genesis (deployment order step 3) logs the active method version, the
	// version the derived baseline's data and batches were made under, and
	// the derived baseline; the lifecycle can then commit its new FC
	// drafts and the KBF drafts it lists, under it. Only an active baseline
	// is logged and lists batches: the stale state is lifted by hand here,
	// as a confirmed re-registration would replace the baseline.
	require.NoError(t, model.UpdateFpBaseline(againID, map[string]any{"status": model.FpBaselineStatusActive}))
	useTestLog(t)
	_, err = InitLog(context.Background())
	require.NoError(t, err)
	logged := map[string]bool{}
	for _, version := range []string{registered.MethodVersion, "v2", active.Version} {
		v, err := model.GetFpMethodVersionTx(model.DB, version)
		require.NoError(t, err)
		require.NotNil(t, v, version)
		logged[version] = v.LogIndex >= 0
	}
	assert.Equal(t, map[string]bool{registered.MethodVersion: true, "v2": false, active.Version: true}, logged,
		"the registration's version and the active one are logged, the one in between is not")
	require.NotEqual(t, registered.MethodVersion, active.Version)
	for _, id := range []string{againData.FC.BatchIDs[0], registered.KBF.BatchIDs[0]} {
		row := batchByID(t, id)
		content, err := OpenBatch(row)
		require.NoError(t, err)
		assert.Equal(t, registered.MethodVersion, content.MethodVersion, "batch %s", id)
		listing, ok, reason, err := CommitEligible(model.DB, row)
		require.NoError(t, err)
		require.True(t, ok, "batch %s: %s", id, reason)
		assert.Equal(t, againID, listing.Id, "batch %s", id)
	}
	assert.Zero(t, executors, "no executor was built")
}

// batchByID reads a probe batch with its content.
func batchByID(t *testing.T, id string) *model.FpProbeBatch {
	t.Helper()
	row, err := model.GetFpProbeBatchByBatchID(id)
	require.NoError(t, err)
	return row
}

// TestCalibrationHonestControl checks the calibration on a
// synthetic honest model with a known 3% per-answer disagreement: the
// simulated honest audits stay within the phase-1 bound (false-positive
// rate at most 1.5 α), a substitute that disagrees on half of its answers is
// detected, detection grows with the substitution rate, and the report is
// reproducible from the seed.
func TestCalibrationHonestControl(t *testing.T) {
	s := *operation_setting.GetFingerprintSetting()
	s.HonestControlRuns, s.SubstitutionControlRuns = 400, 200
	def := CurrentMethodDefinition(&s)
	rng := stats.NewSeededRand(2026)
	answer := func(disagree float64) KBFAnswer { return KBFAnswer{Valid: true, Match: rng.Float64() >= disagree} }

	in := CalibrationInput{Scope: "synthetic", ModelKey: "model-a", Family: "fam-1", Substitutes: []SubstitutePool{{
		ReferenceID: 2, ModelKey: "model-b", Family: "fam-1", KBF: map[string][]KBFAnswer{}, FC: map[string][]string{},
	}}}
	pool := &KBFPool{ItemsPerRequest: 1, Honest: map[string][]KBFAnswer{}}
	for b := range 3 {
		var batch []string
		for i := range 60 {
			id := fmt.Sprintf("item-%d-%02d", b, i)
			batch = append(batch, id)
			if !answer(0.03).Match {
				pool.KSelf++
			}
			pool.NSelf++
			for range 4 {
				pool.Honest[id] = append(pool.Honest[id], answer(0.03))
			}
			for range 2 {
				in.Substitutes[0].KBF[id] = append(in.Substitutes[0].KBF[id], answer(0.5))
			}
		}
		pool.Batches = append(pool.Batches, batch)
	}
	pool.P0 = judge.KBFP0(pool.KSelf, pool.NSelf, def.Thresholds)
	in.KBF = pool
	vector := judge.L1Vector{"s1": 10, "s2": 20, "s3": 30, "s4": 40}
	in.L1, in.Substitutes[0].L1 = vector, vector

	report, err := Calibrate(in, def, Deps{Seed: 5})
	require.NoError(t, err)
	assert.Equal(t, 400, report.Honest.Runs)
	assert.True(t, report.Acceptance.HonestFPROK)
	assert.LessOrEqual(t, report.Honest.Rate, 1.5*s.AlphaAudit)
	assert.Equal(t, 1.0, report.Honest.InconclusiveRate+report.Honest.Rate, "one valid layer never passes")
	assert.LessOrEqual(t, report.Honest.Layers[judge.LayerKBF].Rate, 1.5*s.AlphaAudit)
	assert.Equal(t, 400, report.Honest.Layers[judge.LayerKBF].Valid, "every honest audit has a valid KBF layer")
	assert.Zero(t, report.Honest.HardEvidence, "one tokenizer family gives no L1 evidence")
	require.Len(t, report.Substitution, 1)
	assert.GreaterOrEqual(t, report.Substitution[0].Rate, 0.95)
	require.Len(t, report.Mix, 5)
	assert.LessOrEqual(t, report.Mix[0].Rate, report.Mix[2].Rate)
	assert.LessOrEqual(t, report.Mix[2].Rate, report.Mix[4].Rate)
	assert.Less(t, report.Mix[0].Rate, report.Mix[4].Rate)
	// The ε̂ interval resamples items and assumes requests are not
	// sticky-routed: it covers ε when every request is routed on its own,
	// and the sticky variant (runs of 10 requests on one backend) reports
	// the coverage it loses when that assumption fails.
	require.Len(t, report.MixSticky, 5)
	var independent, sticky float64
	for i := range report.Mix {
		require.NotNil(t, report.Mix[i].Mix)
		require.NotNil(t, report.MixSticky[i].Mix)
		assert.Equal(t, 10, report.MixSticky[i].StickyRun)
		independent += report.Mix[i].Mix.Coverage / 5
		sticky += report.MixSticky[i].Mix.Coverage / 5
	}
	assert.GreaterOrEqual(t, independent, 0.9)
	assert.Less(t, sticky, independent-0.1)
	assert.Equal(t, CalibrationPools{KBFItems: 180, KBFBatches: 3, KBFHonestAnswers: 720, Substitutes: 1, L1Strings: 4}, report.Pools)

	again, err := Calibrate(in, def, Deps{Seed: 5})
	require.NoError(t, err)
	first, err := common.Marshal(report)
	require.NoError(t, err)
	secondJSON, err := common.Marshal(again)
	require.NoError(t, err)
	assert.Equal(t, string(first), string(secondJSON), "the report is reproducible from the seed")

	// Two discriminators of one model (an official and an OpenRouter source)
	// keep the lower detection rate in the distinguishability row.
	twin := in
	twin.Substitutes = []SubstitutePool{in.Substitutes[0], {ReferenceID: 3, ModelKey: "model-b", Family: "fam-1", L1: vector, KBF: pool.Honest}}
	small := s
	small.HonestControlRuns, small.SubstitutionControlRuns = 20, 40
	twinReport, err := Calibrate(twin, CurrentMethodDefinition(&small), Deps{Seed: 5})
	require.NoError(t, err)
	require.Len(t, twinReport.Substitution, 2)
	assert.Less(t, twinReport.Substitution[1].Rate, twinReport.Substitution[0].Rate)
	assert.Equal(t, map[string]float64{"model-b": twinReport.Substitution[1].Rate}, twinReport.Distinguish)

	// The FC doubling flag reads the honest FC false-positive rate itself,
	// and only once enough FC layers were valid that a rate at the limit
	// would show; with fewer the report says so instead.
	fc := &FCPool{Categories: map[string][]string{}, Separate: map[string]int{}, Reference: map[string][]int{}, Honest: map[string][]string{}}
	var questions []string
	for q := range 8 {
		id := fmt.Sprintf("question-%d", q)
		questions = append(questions, id)
		fc.Categories[id], fc.Separate[id], fc.Reference[id] = []string{"a", "b"}, 2, []int{150, 150, 0}
		for range 100 {
			fc.Honest[id] = append(fc.Honest[id], []string{"a", "b"}[rng.IntN(2)])
		}
	}
	fc.Batches = [][]string{questions}
	for _, runs := range []int{100, 200} {
		fcOnly := s
		fcOnly.HonestControlRuns, fcOnly.SubstitutionControlRuns = runs, 1
		fcReport, err := Calibrate(CalibrationInput{Scope: "fc", ModelKey: "model-a", FC: fc}, CurrentMethodDefinition(&fcOnly), Deps{Seed: 5})
		require.NoError(t, err)
		layer := fcReport.Honest.Layers[judge.LayerFC]
		require.Equal(t, runs, layer.Valid)
		assert.Equal(t, float64(layer.BelowAlpha)/float64(runs), fcReport.FCFPR)
		assert.Equal(t, stats.ClopperPearsonUpper(layer.BelowAlpha, runs, 0.95), fcReport.FCFPRUpper95)
		if runs < 149 {
			assert.Contains(t, fcReport.Notes, "fc_runs_insufficient")
			assert.False(t, fcReport.FCReferenceDoublingNeeded)
			continue
		}
		assert.NotContains(t, fcReport.Notes, "fc_runs_insufficient")
		assert.Equal(t, fcReport.FCFPR > 2*s.AlphaAudit, fcReport.FCReferenceDoublingNeeded)
	}

	// A simulated audit draws each source's answers to a question without
	// replacement, as a real audit's fresh requests are: a holdout pool of
	// exactly AuditSamples answers, split like the reference, is asked in
	// full by every audit and always fits (p_j = 1, so p_fc = 1), which
	// draws with replacement would rarely give. Only a pool smaller than
	// AuditSamples is drawn with replacement, and the report counts it.
	few := s
	few.HonestControlRuns, few.SubstitutionControlRuns = 20, 10
	fewDef := CurrentMethodDefinition(&few)
	require.Equal(t, 10, fewDef.Suite.FC.AuditSamples)
	exact := &FCPool{Batches: fc.Batches, Categories: fc.Categories, Separate: fc.Separate, Reference: fc.Reference, Honest: map[string][]string{}}
	substitute := SubstitutePool{ReferenceID: 3, ModelKey: "model-b", FC: map[string][]string{}}
	for i, id := range questions {
		exact.Honest[id] = slices.Concat(slices.Repeat([]string{"a"}, 5), slices.Repeat([]string{"b"}, 5))
		substitute.FC[id] = slices.Repeat([]string{"a"}, 10)
		if i == 0 {
			substitute.FC[id] = []string{"a", "a", "a"}
		}
	}
	exactReport, err := Calibrate(CalibrationInput{Scope: "fc-exact", ModelKey: "model-a", FC: exact, Substitutes: []SubstitutePool{substitute}}, fewDef, Deps{Seed: 5})
	require.NoError(t, err)
	honestFC := exactReport.Honest.Layers[judge.LayerFC]
	assert.Equal(t, 20, honestFC.Valid)
	assert.Equal(t, 1.0, honestFC.PMin, "every honest audit asks each stored answer once")
	assert.Equal(t, [2]int{20 * 8, 0}, [2]int{exactReport.Honest.FCQuestionsDrawn, exactReport.Honest.FCWithReplacement})
	require.Len(t, exactReport.Substitution, 1)
	assert.Equal(t, [2]int{10 * 8, 10}, [2]int{exactReport.Substitution[0].FCQuestionsDrawn, exactReport.Substitution[0].FCWithReplacement},
		"the substitute's three answers to one question are drawn with replacement")
	assert.Contains(t, exactReport.Notes, "fc_drawn_with_replacement:3")
	assert.NotContains(t, exactReport.Notes, "fc_drawn_with_replacement")
	short := *exact
	short.Honest = maps.Clone(exact.Honest)
	short.Honest[questions[0]] = []string{"a", "b"}
	shortReport, err := Calibrate(CalibrationInput{Scope: "fc-short", ModelKey: "model-a", FC: &short}, fewDef, Deps{Seed: 5})
	require.NoError(t, err)
	assert.Equal(t, 20, shortReport.Honest.FCWithReplacement)
	assert.Contains(t, shortReport.Notes, "fc_drawn_with_replacement")

	// A model that gives one answer to every question: each honest table
	// has a single column, which counts as tested at p_j = 1 but leaves
	// nothing to combine, so every honest FC layer is valid with p_fc = 1,
	// none rejects, and the report counts those questions.
	same := &FCPool{Batches: fc.Batches, Categories: map[string][]string{}, Separate: map[string]int{}, Reference: map[string][]int{}, Honest: map[string][]string{}}
	for _, id := range questions {
		same.Categories[id], same.Separate[id], same.Reference[id] = []string{"a"}, 1, []int{300, 0}
		same.Honest[id] = slices.Repeat([]string{"a"}, 10)
	}
	sameReport, err := Calibrate(CalibrationInput{Scope: "fc-same", ModelKey: "model-a", FC: same}, fewDef, Deps{Seed: 5})
	require.NoError(t, err)
	sameFC := sameReport.Honest.Layers[judge.LayerFC]
	assert.Equal(t, [2]int{20, 0}, [2]int{sameFC.Valid, sameFC.BelowAlpha})
	assert.Equal(t, [2]float64{1, 1}, [2]float64{sameFC.PMin, sameFC.PMax})
	assert.Zero(t, sameReport.Honest.Rejections)
	assert.Equal(t, [2]float64{8, 8}, [2]float64{sameReport.Honest.FCTestedMean, sameReport.Honest.FCSingleColumnMean})
	assert.NotContains(t, sameReport.Notes, "fc_layer_mostly_untested")

	_, err = Calibrate(CalibrationInput{Scope: "empty"}, def, Deps{})
	assert.Error(t, err, "a calibration needs KBF or FC data")
	broken := *pool
	broken.P0 = math.NaN()
	_, err = Calibrate(CalibrationInput{Scope: "nan", KBF: &broken}, def, Deps{})
	assert.Error(t, err)
}

// fpPhase2AddedColumns are the columns phase 2 adds to the tables of phase 1.
var fpPhase2AddedColumns = map[string][]string{
	"fp_baselines":     {"verified_at", "drift_run_id", "stale_at", "stale_reason"},
	"fp_probe_batches": {"max_uses", "max_days", "reveal_delay_days", "reviewed_at", "reviewed_by"},
	"fp_runs": {"network_policy", "scheduled_at", "window_end", "seed", "plan_hash", "trigger_kind",
		"trigger_ref", "confirm_of", "audit_target_id", "valid_layers", "decision_reason", "bh_state",
		"e_value", "monitored_at", "probes_sent", "budget_day", "budget_line", "reserved_tokens",
		"ref_reserved_tokens", "reserved_usd", "ref_reserved_usd", "ref_tokens_used", "ref_cost_usd",
		"settled_at", "heartbeat_at"},
	"fp_passive_stats": {"n_stream", "n_usage_estimated", "n_cache_eligible", "n_reasoning_eligible",
		"latency_hist", "tps_ns_hist", "token_delta_hist", "token_skip_reasons", "usage_states", "request_id_classes"},
	"fp_model_status": {"reason", "baseline_id", "audit_target_id", "method_version", "review_since",
		"e_alarm_run_id", "l1_flag_at", "confirm_attempts", "state_log_index", "notes"},
	"fp_incidents":   {"recovered_at"},
	"fp_log_entries": {"model_key", "subject", "model_key_hash"},
	"fp_anchors": {"target", "digest", "request_body", "external_id", "external_index", "attempts",
		"next_attempt_at", "last_error", "alerted_at", "updated_at"},
}

// fpPhase2AddedIndexes are the indexes phase 2 adds to the tables of phase 1.
var fpPhase2AddedIndexes = []string{
	"idx_fp_runs_finished", "idx_fp_log_entries_type", "idx_fp_log_entries_model",
	"idx_fp_log_entries_subject", "idx_fp_anchors_target", "idx_fp_anchors_due",
}

// fpPhase2NewTables are the tables phase 2 creates.
var fpPhase2NewTables = []string{
	"fp_log_state", "fp_audit_accounts", "fp_passive_alarms", "fp_token_framings",
	"fp_audit_targets", "fp_run_requests", "fp_budget_days", "fp_admin_notices",
}

// fpPhase1Shape derives the phase-1 shape of a table from its model: the
// fields of the added columns are left out and the added indexes are cut
// from the tags. The other tags did not change in phase 2, so the shape
// migrates to the phase-1 schema.
func fpPhase1Shape(t *testing.T, value any, table string) any {
	t.Helper()
	parsed, err := schema.Parse(value, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)
	typ := reflect.TypeOf(value).Elem()
	var fields []reflect.StructField
	for i := range typ.NumField() {
		field := typ.Field(i)
		if slices.Contains(fpPhase2AddedColumns[table], parsed.LookUpField(field.Name).DBName) {
			continue
		}
		var parts []string
		for part := range strings.SplitSeq(field.Tag.Get("gorm"), ";") {
			added := slices.ContainsFunc(fpPhase2AddedIndexes, func(index string) bool {
				return strings.Contains(part, ":"+index+",") || strings.HasSuffix(part, ":"+index)
			})
			if !added {
				parts = append(parts, part)
			}
		}
		field.Tag = reflect.StructTag(`gorm:"` + strings.Join(parts, ";") + `"`)
		fields = append(fields, field)
	}
	return reflect.New(reflect.StructOf(fields)).Interface()
}

// fpDDLRecorder is a GORM logger that keeps the schema statements it sees.
type fpDDLRecorder struct {
	mu         sync.Mutex
	statements []string
}

func (r *fpDDLRecorder) LogMode(logger.LogLevel) logger.Interface { return r }
func (r *fpDDLRecorder) Info(context.Context, string, ...any)     {}
func (r *fpDDLRecorder) Warn(context.Context, string, ...any)     {}
func (r *fpDDLRecorder) Error(context.Context, string, ...any)    {}

func (r *fpDDLRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	statement, _ := fc()
	statement = strings.TrimSpace(statement)
	verb, _, _ := strings.Cut(statement, " ")
	switch strings.ToUpper(verb) {
	case "CREATE", "ALTER", "DROP", "COMMENT", "RENAME", "TRUNCATE":
		r.mu.Lock()
		r.statements = append(r.statements, statement)
		r.mu.Unlock()
	}
}

// fpSchemaSnapshot describes the columns and indexes of every fingerprint
// table as the database reports them.
func fpSchemaSnapshot(t *testing.T, db *gorm.DB) map[string][]string {
	t.Helper()
	snapshot := map[string][]string{}
	for _, value := range fpTestTables() {
		table := value.(schema.Tabler).TableName()
		columns, err := db.Migrator().ColumnTypes(value)
		require.NoError(t, err)
		var lines []string
		for _, column := range columns {
			full, _ := column.ColumnType()
			nullable, nullableOK := column.Nullable()
			def, defOK := column.DefaultValue()
			length, lengthOK := column.Length()
			unique, uniqueOK := column.Unique()
			primary, primaryOK := column.PrimaryKey()
			lines = append(lines, fmt.Sprintf("column %s %s %s null=%v/%v default=%q/%v length=%d/%v unique=%v/%v primary=%v/%v",
				column.Name(), column.DatabaseTypeName(), full, nullable, nullableOK, def, defOK,
				length, lengthOK, unique, uniqueOK, primary, primaryOK))
		}
		indexes, err := db.Migrator().GetIndexes(value)
		require.NoError(t, err)
		for _, index := range indexes {
			unique, uniqueOK := index.Unique()
			primary, primaryOK := index.PrimaryKey()
			lines = append(lines, fmt.Sprintf("index %s %v unique=%v/%v primary=%v/%v",
				index.Name(), index.Columns(), unique, uniqueOK, primary, primaryOK))
		}
		slices.Sort(lines)
		snapshot[table] = lines
	}
	return snapshot
}

// TestPhase2SchemaIsAdditiveAndIdempotent upgrades a phase-1 schema holding
// rows: the migration only creates the 8 new tables, adds the 68 new columns
// and creates the 6 new indexes; a second migration changes nothing; the
// upgraded schema equals a fresh one; old rows read the phase-1 meaning of
// every new column; no column has a reserved name; and the new float
// columns refuse NaN.
func TestPhase2SchemaIsAdditiveAndIdempotent(t *testing.T) {
	upgraded, _ := openTestDatabase(t, "_upgraded")
	fresh, _ := openTestDatabase(t, "_fresh")

	for _, value := range fpTestTables() {
		table := value.(schema.Tabler).TableName()
		if slices.Contains(fpPhase2NewTables, table) {
			continue
		}
		if _, altered := fpPhase2AddedColumns[table]; altered {
			require.NoError(t, upgraded.Table(table).AutoMigrate(fpPhase1Shape(t, value, table)), table)
		} else {
			require.NoError(t, upgraded.AutoMigrate(value), table)
		}
	}
	// Rows written by phase 1, naming phase-1 columns only.
	for _, row := range []struct {
		statement string
		args      []any
	}{
		{"INSERT INTO fp_baselines (model_key, source_type, status) VALUES (?, ?, ?)", []any{"model-a", "official", "active"}},
		{"INSERT INTO fp_probe_batches (batch_id, layer, status, content_encrypted) VALUES (?, ?, ?, ?)", []any{"batch-1", "kbf", "active", false}},
		{"INSERT INTO fp_runs (kind, model_key, status) VALUES (?, ?, ?)", []any{"baseline", "model-a", "succeeded"}},
		{"INSERT INTO fp_passive_stats (bucket_hour, node_id, model_key, n) VALUES (?, ?, ?, ?)", []any{3600, "node-1", "model-a", 5}},
		{"INSERT INTO fp_model_status (model_key, path, state) VALUES (?, ?, ?)", []any{"model-a", "e2e", "pending"}},
		{"INSERT INTO fp_incidents (model_key, opened_at) VALUES (?, ?)", []any{"model-a", 100}},
		{"INSERT INTO fp_log_entries (log_index, type) VALUES (?, ?)", []any{0, "genesis"}},
		{"INSERT INTO fp_anchors (checkpoint_size, kind, status) VALUES (?, ?, ?)", []any{1, "ots", "pending"}},
	} {
		require.NoError(t, upgraded.Exec(row.statement, row.args...).Error, row.statement)
	}

	recorder := &fpDDLRecorder{}
	require.NoError(t, upgraded.Session(&gorm.Session{Logger: recorder}).AutoMigrate(fpTestTables()...))
	addColumn := regexp.MustCompile("^ALTER TABLE [`\"]?(\\w+)[`\"]? ADD [`\"]?(\\w+)[`\"]? ")
	createTable := regexp.MustCompile("^CREATE TABLE [`\"]?(\\w+)[`\"]?")
	createIndex := regexp.MustCompile("^CREATE (?:UNIQUE )?INDEX (?:IF NOT EXISTS )?[`\"]?(\\w+)[`\"]? ON [`\"]?(\\w+)[`\"]?")
	var addedColumns, createdTables, oldTableIndexes, other []string
	for _, statement := range recorder.statements {
		if match := addColumn.FindStringSubmatch(statement); match != nil {
			addedColumns = append(addedColumns, match[1]+"."+match[2])
		} else if match := createTable.FindStringSubmatch(statement); match != nil {
			createdTables = append(createdTables, match[1])
		} else if match := createIndex.FindStringSubmatch(statement); match != nil {
			if !slices.Contains(fpPhase2NewTables, match[2]) {
				oldTableIndexes = append(oldTableIndexes, match[1])
			}
		} else {
			other = append(other, statement)
		}
	}
	var wantColumns []string
	for table, columns := range fpPhase2AddedColumns {
		for _, column := range columns {
			wantColumns = append(wantColumns, table+"."+column)
		}
	}
	require.Len(t, wantColumns, 68)
	assert.ElementsMatch(t, wantColumns, addedColumns, "added columns")
	assert.ElementsMatch(t, fpPhase2NewTables, createdTables, "created tables")
	assert.ElementsMatch(t, fpPhase2AddedIndexes, oldTableIndexes, "indexes created on phase-1 tables")
	assert.Empty(t, other, "no other schema statement (no DROP, no column change)")

	second := &fpDDLRecorder{}
	require.NoError(t, upgraded.Session(&gorm.Session{Logger: second}).AutoMigrate(fpTestTables()...))
	assert.Empty(t, second.statements, "a second migration changes nothing")

	require.NoError(t, fresh.AutoMigrate(fpTestTables()...))
	assert.Equal(t, fpSchemaSnapshot(t, fresh), fpSchemaSnapshot(t, upgraded), "upgraded and fresh schemas")

	// Old rows read the phase-1 meaning of every new column.
	var run model.FpRun
	require.NoError(t, upgraded.First(&run).Error)
	assert.Equal(t, "", run.TriggerKind)
	assert.Equal(t, "", run.NetworkPolicy)
	assert.Zero(t, run.HeartbeatAt)
	assert.Zero(t, run.ProbesSent)
	assert.Zero(t, run.EValue)
	assert.Equal(t, model.FpLogIndexNone, run.LogIndex)
	var anchor model.FpAnchor
	require.NoError(t, upgraded.First(&anchor).Error)
	assert.Equal(t, int64(-1), anchor.ExternalIndex)
	assert.Equal(t, "", anchor.Target)
	assert.Zero(t, anchor.NextAttemptAt)
	var status model.FpModelStatus
	require.NoError(t, upgraded.First(&status).Error)
	assert.Equal(t, int64(-1), status.StateLogIndex)
	assert.Zero(t, status.ReviewSince)
	var baseline model.FpBaseline
	require.NoError(t, upgraded.First(&baseline).Error)
	assert.Zero(t, baseline.VerifiedAt)
	assert.Equal(t, "", baseline.StaleReason)
	var batch model.FpProbeBatch
	require.NoError(t, upgraded.First(&batch).Error)
	assert.Zero(t, batch.MaxUses)
	assert.Zero(t, batch.ReviewedAt)
	var incident model.FpIncident
	require.NoError(t, upgraded.First(&incident).Error)
	assert.Zero(t, incident.RecoveredAt)
	var entry model.FpLogEntry
	require.NoError(t, upgraded.First(&entry).Error)
	assert.Equal(t, "", entry.Subject)
	assert.Equal(t, "", entry.ModelKey)
	assert.Equal(t, "", entry.ModelKeyHash, "an entry without a model has no model hash")
	var stat model.FpPassiveStat
	require.NoError(t, upgraded.First(&stat).Error)
	assert.Equal(t, int64(5), stat.N)
	assert.Zero(t, stat.NStream)
	assert.Equal(t, "", stat.UsageStates)

	reserved := []string{"trigger", "group", "key", "window", "lines", "day", "match"}
	for _, value := range fpTestTables() {
		columns, err := upgraded.Migrator().ColumnTypes(value)
		require.NoError(t, err)
		for _, column := range columns {
			assert.NotContains(t, reserved, strings.ToLower(column.Name()), value.(schema.Tabler).TableName())
		}
	}

	nan := math.NaN()
	for name, row := range map[string]any{
		"fp_runs.e_value":              &model.FpRun{EValue: nan},
		"fp_runs.reserved_usd":         &model.FpRun{ReservedUsd: nan},
		"fp_runs.ref_reserved_usd":     &model.FpRun{RefReservedUsd: nan},
		"fp_runs.ref_cost_usd":         &model.FpRun{RefCostUsd: math.Inf(1)},
		"fp_run_requests.cost_usd":     &model.FpRunRequest{CostUsd: nan},
		"fp_budget_days.reserved_usd":  &model.FpBudgetDay{ReservedUsd: nan},
		"fp_budget_days.spent_usd":     &model.FpBudgetDay{SpentUsd: math.Inf(-1)},
		"fp_passive_alarms.p_value":    &model.FpPassiveAlarm{PValue: nan},
		"fp_model_status.e_value (p1)": &model.FpModelStatus{ModelKey: "model-b", Path: "e2e", EValue: nan},
	} {
		err := upgraded.Create(row).Error
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "must be a finite number", name)
	}
}

// fpMessageKey returns the key and parameters of a *common.Message error.
func fpMessageKey(t *testing.T, err error) (string, map[string]any) {
	t.Helper()
	var message *common.Message
	require.True(t, errors.As(err, &message), "%v is not a console message", err)
	return message.Key, message.Params
}

// TestFingerprintSettingsPhase2 checks the validator of every phase-2
// setting at its boundaries with the exact message keys, the reserved and
// unknown names, the clamping getter, that every field validates at its
// default, and the JSON-list getters.
func TestFingerprintSettingsPhase2(t *testing.T) {
	const (
		rangeKey     = "Setting {{key}} must be an integer between {{min}} and {{max}}"
		numberKey    = "Setting {{key}} must be a number between {{min}} and {{max}}"
		boolKey      = "Value must be true or false"
		originKey    = "Setting {{key}} must be an https origin such as https://api.example.com, without path, query or credentials"
		logIDKey     = "Setting {{key}} must be 64 lowercase hexadecimal characters"
		calendarsKey = "Setting {{key}} must list at least {{min}} https calendars on different hosts"
		hostsKey     = "Setting {{key}} must be a JSON list of {{min}} to {{max}} host names"
		urlsKey      = "Setting {{key}} must be a JSON list of https URLs"
		profilesKey  = "Setting {{key}} must be a JSON list of client profiles"
		headerKey    = "Client profile {{id}} sets header {{header}}, which is not allowed"
		userAgentKey = "Client profile {{id}} must set a User-Agent header"
		reservedKey  = "Setting {{key}} is reserved for a later version"
		unknownKey   = "Unknown fingerprint setting: {{key}}"
	)
	prefix := operation_setting.FingerprintOptionKeyPrefix

	type row struct {
		name, value, wantKey string
	}
	var rows []row
	for _, name := range []string{"public_log_enabled", "batch_activate_after_anchor", "e2e_allow_private_resolution", "passive_channel_diagnosis"} {
		rows = append(rows, row{name, "true", ""}, row{name, "false", ""}, row{name, "1", boolKey})
	}
	for _, r := range []struct {
		name     string
		min, max int
	}{
		{"batch_active_per_layer", 2, 20},
		{"e2e_low_balance_quota", 0, common.MaxWalletQuota},
		{"audit_window_minutes", 30, 1440},
		{"audit_concurrency", 1, 64},
		{"audit_request_timeout_seconds", 30, 600},
		{"confirm_window_minutes", 10, 240},
		{"drift_interval_days", 1, 13},
		{"channel_diag_max_channels", 0, 50},
		{"channel_diag_daily_per_model", 0, 10},
		{"lineup_sessions_per_batch", 8, 200},
		{"lineup_batches", 1, 20},
		{"probe_result_retention_days", 30, 3650},
		{"run_request_retention_days", 7, 365},
		{"passive_hourly_retention_days", 9, 90},
		{"passive_retention_days", 30, 3650},
		{"passive_confirms_per_day", 0, 48},
	} {
		rows = append(rows,
			row{r.name, strconv.Itoa(r.min), ""}, row{r.name, strconv.Itoa(r.max), ""},
			row{r.name, strconv.Itoa(r.min - 1), rangeKey}, row{r.name, strconv.Itoa(r.max + 1), rangeKey},
			row{r.name, "1.5", rangeKey})
	}
	rows = append(rows,
		row{"confirm_reserve_share", "0", ""}, row{"confirm_reserve_share", "0.9", ""},
		row{"confirm_reserve_share", "-0.01", numberKey}, row{"confirm_reserve_share", "0.91", numberKey},
		row{"confirm_reserve_share", "NaN", numberKey},
		row{"budget_reserve_factor", "1", ""}, row{"budget_reserve_factor", "10", ""},
		row{"budget_reserve_factor", "0.99", numberKey}, row{"budget_reserve_factor", "10.01", numberKey},
	)
	for _, name := range []string{"log_rekor_url", "e2e_base_url"} {
		rows = append(rows,
			row{name, "https://api.example.com", ""},
			row{name, "https://API.Example.com:443/", ""},
			row{name, "http://api.example.com", originKey},
			row{name, "https://api.example.com/v1", originKey},
			row{name, "https://user@api.example.com", originKey},
			row{name, "https://api.example.com?x=1", originKey},
			row{name, "https://api.example.com?", originKey},
			row{name, "https://api.example.com#top", originKey},
			row{name, "https://api.example.com:8443", originKey},
			row{name, "https://203.0.113.7", originKey},
			row{name, "https://[2001:db8::1]", originKey},
			row{name, "https://localhost", originKey},
			row{name, "https://api.localhost", originKey},
			row{name, "https://intranet", originKey},
			row{name, "https://example.123", originKey},
			row{name, "https://-bad.example.com", originKey},
			row{name, " https://api.example.com", originKey},
		)
	}
	rows = append(rows,
		row{"log_rekor_url", "https://rekor.sigstore.dev", ""},
		row{"log_rekor_url", "https://rekor.sigstage.dev", ""},
		row{"log_rekor_url", "", originKey},
		row{"e2e_base_url", "", ""},
		row{"log_rekor_log_id", "c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d", ""},
		row{"log_rekor_log_id", "d32f30a3c32d639c2b762205a21c7bb07788e68283a4ae6f42118723a1bea496", ""},
		row{"log_rekor_log_id", strings.Repeat("A", 64), logIDKey},
		row{"log_rekor_log_id", strings.Repeat("a", 63), logIDKey},
		row{"log_rekor_log_id", strings.Repeat("a", 65), logIDKey},
		row{"log_rekor_log_id", strings.Repeat("g", 64), logIDKey},
		row{"log_rekor_log_id", "", logIDKey},
	)
	calendars := func(hosts ...string) string {
		list := make([]string, len(hosts))
		for i, host := range hosts {
			list[i] = `"https://` + host + `"`
		}
		return "[" + strings.Join(list, ",") + "]"
	}
	numbered := func(count int, format string) []string {
		list := make([]string, count)
		for i := range list {
			list[i] = fmt.Sprintf(format, i)
		}
		return list
	}
	rows = append(rows,
		row{"log_ots_calendars", calendars("a.example.org", "b.example.org", "c.example.net"), ""},
		row{"log_ots_calendars", calendars(numbered(8, "c%d.example.org")...), ""},
		row{"log_ots_calendars", calendars("a.example.org", "b.example.org"), calendarsKey},
		row{"log_ots_calendars", calendars(numbered(9, "c%d.example.org")...), calendarsKey},
		row{"log_ots_calendars", calendars("a.example.org", "A.example.org", "c.example.net"), calendarsKey},
		row{"log_ots_calendars", `["https://a.example.org","https://b.example.org","http://c.example.net"]`, calendarsKey},
		row{"log_ots_calendars", `["https://a.example.org","https://b.example.org","https://c.example.net/x"]`, calendarsKey},
		row{"log_ots_calendars", "not json", calendarsKey},
		row{"log_ots_upgrade_hosts", `["alice.example.org"]`, ""},
		row{"log_ots_upgrade_hosts", `["` + strings.Join(numbered(16, "h%d.example.org"), `","`) + `"]`, ""},
		row{"log_ots_upgrade_hosts", `[]`, hostsKey},
		row{"log_ots_upgrade_hosts", `["` + strings.Join(numbered(17, "h%d.example.org"), `","`) + `"]`, hostsKey},
		row{"log_ots_upgrade_hosts", `["https://alice.example.org"]`, hostsKey},
		row{"log_ots_upgrade_hosts", `["alice.example.org:443"]`, hostsKey},
		row{"log_ots_upgrade_hosts", `["192.0.2.1"]`, hostsKey},
		row{"log_ots_upgrade_hosts", `["localhost"]`, hostsKey},
		row{"log_ots_upgrade_hosts", `"alice.example.org"`, hostsKey},
		row{"log_btc_header_sources", `["https://a.example.org/api","https://b.example.org/api/"]`, ""},
		row{"log_btc_header_sources", `["https://` + strings.Join(numbered(6, "s%d.example.org"), `","https://`) + `"]`, ""},
		row{"log_btc_header_sources", `["https://a.example.org/api"]`, urlsKey},
		row{"log_btc_header_sources", `["https://` + strings.Join(numbered(7, "s%d.example.org"), `","https://`) + `"]`, urlsKey},
		row{"log_btc_header_sources", `["https://a.example.org/api","http://b.example.org/api"]`, urlsKey},
		row{"log_btc_header_sources", `["https://a.example.org/api","https://b.example.org/api?x=1"]`, urlsKey},
		row{"log_btc_header_sources", `["https://a.example.org/api","https://u:p@b.example.org/api"]`, urlsKey},
		row{"log_btc_header_sources", `["https://a.example.org/api","https://10.0.0.1/api"]`, urlsKey},
		row{"log_btc_header_sources", "not json", urlsKey},
	)
	profile := func(id string, headers ...string) string {
		fields := make([]string, 0, len(headers)/2)
		for i := 0; i+1 < len(headers); i += 2 {
			fields = append(fields, fmt.Sprintf(`{"name":%q,"value":%q}`, headers[i], headers[i+1]))
		}
		return fmt.Sprintf(`{"id":%q,"headers":{"*":[%s]}}`, id, strings.Join(fields, ","))
	}
	list := func(profiles ...string) string { return "[" + strings.Join(profiles, ",") + "]" }
	ua := []string{"User-Agent", "Client/1.0"}
	manyHeaders := func(count int) []string {
		headers := slices.Clone(ua)
		for i := range count - 1 {
			headers = append(headers, fmt.Sprintf("X-Extra-%d", i), "v")
		}
		return headers
	}
	rows = append(rows,
		row{"e2e_client_profiles", "", ""},
		row{"e2e_client_profiles", list(profile("sdk-a", "User-Agent", "Client/1.0", "X-Stainless-Lang", "js"), profile("plain_http", ua...)), ""},
		row{"e2e_client_profiles", `[{"id":"sdk","headers":{"openai":[{"name":"User-Agent","value":"a"}],"*":[{"name":"user-agent","value":"b"}]}}]`, ""},
		row{"e2e_client_profiles", list(profile("full", manyHeaders(16)...)), ""},
		row{"e2e_client_profiles", "[]", profilesKey},
		row{"e2e_client_profiles", "not json", profilesKey},
		row{"e2e_client_profiles", list(slices.Repeat([]string{profile("p", ua...)}, 1)...) + " ", ""},
		row{"e2e_client_profiles", list(profile("dup", ua...), profile("dup", ua...)), profilesKey},
		row{"e2e_client_profiles", list(profile("Upper", ua...)), profilesKey},
		row{"e2e_client_profiles", list(profile(strings.Repeat("a", 33), ua...)), profilesKey},
		row{"e2e_client_profiles", list(profile("empty")), profilesKey},
		row{"e2e_client_profiles", `[{"id":"none","headers":{}}]`, profilesKey},
		row{"e2e_client_profiles", `[{"id":"proto","headers":{"Bad Proto":[{"name":"User-Agent","value":"a"}]}}]`, profilesKey},
		row{"e2e_client_profiles", list(profile("many", manyHeaders(17)...)), profilesKey},
		row{"e2e_client_profiles", list(profile("name", "User-Agent", "a", "Bad Name", "v")), profilesKey},
		row{"e2e_client_profiles", list(profile("long", "User-Agent", "a", strings.Repeat("x", 65), "v")), profilesKey},
		row{"e2e_client_profiles", list(profile("value", "User-Agent", "café")), profilesKey},
		row{"e2e_client_profiles", list(profile("value", "User-Agent", strings.Repeat("v", 257))), profilesKey},
		row{"e2e_client_profiles", list(profile("twice", "User-Agent", "a", "user-agent", "b")), profilesKey},
		row{"e2e_client_profiles", list(profile("auth", "User-Agent", "a", "Authorization", "Bearer x")), headerKey},
		row{"e2e_client_profiles", list(profile("fwd", "User-Agent", "a", "X-Forwarded-For", "192.0.2.1")), headerKey},
		row{"e2e_client_profiles", list(profile("proxy", "User-Agent", "a", "Proxy-Authorization", "x")), headerKey},
		row{"e2e_client_profiles", list(profile("site", "User-Agent", "a", "X-Oneapi-Request-Id", "x")), headerKey},
		row{"e2e_client_profiles", list(profile("gzip", "User-Agent", "a", "Accept-Encoding", "gzip")), headerKey},
		row{"e2e_client_profiles", list(profile("noua", "X-Stainless-Lang", "js")), userAgentKey},
		row{"e2e_client_profiles", list(profile("emptyua", "User-Agent", "")), userAgentKey},
	)
	manyProfiles := make([]string, 21)
	for i := range manyProfiles {
		manyProfiles[i] = profile(fmt.Sprintf("p%d", i), ua...)
	}
	rows = append(rows,
		row{"e2e_client_profiles", list(manyProfiles[:20]...), ""},
		row{"e2e_client_profiles", list(manyProfiles...), profilesKey},
	)
	for _, name := range []string{"filler_source", "filler_corpus_version", "disguise_enabled", "disguise_version",
		"budget_unit", "daily_e2e_usd_budget", "daily_reference_usd_budget", "effort_pin_check_enabled",
		"effort_pin_checks_per_model_per_day", "long_context_check_enabled", "long_context_checks_per_model_per_day",
		"long_context_input_tokens", "audit_account_rotation_days"} {
		rows = append(rows, row{name, "1", reservedKey})
	}
	for _, name := range []string{"e2e_stream_share", "confirms_per_model_per_day", "channel_diag_stop_at", "source_policy"} {
		rows = append(rows, row{name, "1", unknownKey})
	}

	for _, r := range rows {
		err := operation_setting.ValidateFingerprintOption(prefix+r.name, r.value)
		if r.wantKey == "" {
			assert.NoError(t, err, "%s=%q", r.name, r.value)
			continue
		}
		if !assert.Error(t, err, "%s=%q", r.name, r.value) {
			continue
		}
		key, params := fpMessageKey(t, err)
		assert.Equal(t, r.wantKey, key, "%s=%q", r.name, r.value)
		if strings.Contains(r.wantKey, "{{key}}") {
			assert.Equal(t, prefix+r.name, params["key"], "%s=%q", r.name, r.value)
		}
		if strings.HasPrefix(r.wantKey, "Client profile") {
			assert.NotEmpty(t, params["id"], "%s=%q", r.name, r.value)
		}
	}
	require.NoError(t, operation_setting.ValidateFingerprintE2EBaseURL("https://api.example.com"))
	key, params := fpMessageKey(t, operation_setting.ValidateFingerprintE2EBaseURL("http://api.example.com"))
	assert.Equal(t, originKey, key)
	assert.Equal(t, prefix+"e2e_base_url", params["key"])
	key, params = fpMessageKey(t, operation_setting.ValidateFingerprintOption(prefix+"e2e_client_profiles",
		list(profile("auth", "User-Agent", "a", "Cookie", "x"))))
	assert.Equal(t, headerKey, key)
	assert.Equal(t, map[string]any{"id": "auth", "header": "Cookie"}, params)

	// Every field validates at its default, so every field is in a table.
	defaults, err := config.ConfigToMap(operation_setting.GetFingerprintSetting())
	require.NoError(t, err)
	fieldCount := 0
	for field := range reflect.TypeFor[operation_setting.FingerprintSetting]().Fields() {
		tag := strings.Split(field.Tag.Get("json"), ",")[0]
		value, ok := defaults[tag]
		require.True(t, ok, tag)
		assert.NoError(t, operation_setting.ValidateFingerprintOption(prefix+tag, value), tag)
		fieldCount++
	}
	assert.Equal(t, 38+29, fieldCount)

	// The clamping getter, with values loaded as the option loader loads them.
	saved := map[string]string{}
	for key, value := range config.GlobalConfig.ExportAllConfigs() {
		if strings.HasPrefix(key, prefix) {
			saved[key] = value
		}
	}
	t.Cleanup(func() { require.NoError(t, config.GlobalConfig.LoadFromDB(saved)) })
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		prefix + "log_rekor_url":                 "http://rekor.example.org",
		prefix + "log_rekor_log_id":              "XYZ",
		prefix + "log_ots_calendars":             "[]",
		prefix + "log_ots_upgrade_hosts":         `["127.0.0.1"]`,
		prefix + "log_btc_header_sources":        `["https://a.example.org"]`,
		prefix + "e2e_base_url":                  "https://API.Example.com:443/",
		prefix + "e2e_client_profiles":           "[]",
		prefix + "audit_concurrency":             "0",
		prefix + "confirm_reserve_share":         "0.95",
		prefix + "passive_retention_days":        "40",
		prefix + "passive_hourly_retention_days": "60",
	}))
	s := operation_setting.GetFingerprintSetting()
	assert.Equal(t, "https://rekor.sigstore.dev", s.LogRekorURL)
	assert.Equal(t, "c0d23d6ad406973f9559f3ba2d1ca01f84147d8ffc5b8445c224f98b9591801d", s.LogRekorLogID)
	assert.Equal(t, saved[prefix+"log_ots_calendars"], s.LogOTSCalendars)
	assert.Equal(t, saved[prefix+"log_ots_upgrade_hosts"], s.LogOTSUpgradeHosts)
	assert.Equal(t, saved[prefix+"log_btc_header_sources"], s.LogBTCHeaderSources)
	assert.Equal(t, "https://api.example.com", s.E2EBaseURL, "lower case, without the default port and the trailing slash")
	assert.Equal(t, "", s.E2EClientProfiles)
	assert.Equal(t, 8, s.AuditConcurrency)
	assert.Equal(t, 0.25, s.ConfirmReserveShare)
	assert.Equal(t, 40, s.PassiveRetentionDays)
	assert.Equal(t, 40, s.PassiveHourlyRetentionDays, "hourly retention is clamped to the retention")
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		prefix + "passive_retention_days":        "30",
		prefix + "passive_hourly_retention_days": "14",
		prefix + "log_rekor_url":                 "https://rekor.sigstage.dev",
	}))
	s = operation_setting.GetFingerprintSetting()
	assert.Equal(t, 14, s.PassiveHourlyRetentionDays)
	assert.Equal(t, "https://rekor.sigstage.dev", s.LogRekorURL)
	require.NoError(t, config.GlobalConfig.LoadFromDB(saved))

	// The JSON-list getters parse the defaults.
	s = operation_setting.GetFingerprintSetting()
	assert.Equal(t, []string{"https://a.pool.opentimestamps.org", "https://a.pool.eternitywall.com", "https://ots.btc.catallaxy.com"}, s.OTSCalendars())
	assert.Equal(t, []string{"alice.btc.calendar.opentimestamps.org", "bob.btc.calendar.opentimestamps.org",
		"finney.calendar.eternitywall.com", "btc.calendar.catallaxy.com"}, s.OTSUpgradeHosts())
	assert.Equal(t, []string{"https://blockstream.info/api", "https://mempool.space/api"}, s.BTCHeaderSources())
	custom := *s
	custom.LogOTSCalendars = `["https://A.example.org/","https://b.example.org:443","https://c.example.org"]`
	custom.LogBTCHeaderSources = `["https://A.example.org/api/","https://b.example.org:443"]`
	custom.LogOTSUpgradeHosts = "broken"
	assert.Equal(t, []string{"https://a.example.org", "https://b.example.org", "https://c.example.org"}, custom.OTSCalendars())
	assert.Equal(t, []string{"https://a.example.org/api", "https://b.example.org"}, custom.BTCHeaderSources())
	assert.Equal(t, s.OTSUpgradeHosts(), custom.OTSUpgradeHosts(), "an invalid list falls back to the default")
}

// TestRunRequestClaim checks the claim and completion compare-and-set of a
// run request: of two concurrent claims of one attempt exactly one wins, and
// a writer of a stale attempt cannot complete the row.
func TestRunRequestClaim(t *testing.T) {
	useTestDatabase(t)
	run := model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: "model-a",
		Status: model.FpRunStatusRunning, NetworkPolicy: model.FpNetworkPolicyPublic}
	require.NoError(t, model.CreateFpRun(&run))
	rows := []model.FpRunRequest{{RunId: run.Id, Seq: 1, Layer: "kbf", SlotRole: model.FpSlotRoleAudited, ProbeId: "item-1", DueAt: 100}}
	require.NoError(t, model.InsertFpRunRequests(model.DB, rows))
	id := rows[0].Id
	require.NotZero(t, id)

	start := make(chan struct{})
	won := make([]bool, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			errs[i] = model.DB.Transaction(func(tx *gorm.DB) error {
				var err error
				won[i], err = model.ClaimFpRunRequest(tx, id, 1, 200+int64(i))
				return err
			})
		})
	}
	close(start)
	wg.Wait()
	require.NoError(t, errors.Join(errs...))
	require.NotEqual(t, won[0], won[1], "exactly one claim wins")
	winner := int64(slices.Index(won, true))
	read := func() model.FpRunRequest {
		var row model.FpRunRequest
		require.NoError(t, model.DB.First(&row, "id = ?", id).Error)
		return row
	}
	row := read()
	assert.Equal(t, model.FpRunRequestStatusSent, row.Status)
	assert.Equal(t, 1, row.Attempts)
	assert.Equal(t, 200+winner, row.SentAt, "the losing claim changed nothing")

	again, err := model.ClaimFpRunRequest(model.DB, id, 1, 300)
	require.NoError(t, err)
	assert.False(t, again, "a sent row cannot be claimed")
	_, err = model.ClaimFpRunRequest(model.DB, id, 0, 300)
	require.Error(t, err)
	_, err = model.CompleteFpRunRequest(model.DB, id, 1, map[string]any{"status": model.FpRunRequestStatusSent})
	require.Error(t, err, "a completion must leave the sent status")

	// The attempt-1 writer loses its lease; the row is planned again and
	// claimed by attempt 2.
	replanned, err := model.CompleteFpRunRequest(model.DB, id, 1, map[string]any{"status": model.FpRunRequestStatusPlanned, "due_at": int64(300)})
	require.NoError(t, err)
	require.True(t, replanned)
	claimed, err := model.ClaimFpRunRequest(model.DB, id, 2, 310)
	require.NoError(t, err)
	require.True(t, claimed)

	outcome := func(tokens int64, cost float64, resultID int64) map[string]any {
		return map[string]any{
			"status": model.FpRunRequestStatusAnswered, "done_at": int64(400), "input_tokens": tokens,
			"output_tokens": tokens, "cost_usd": cost, "result_id": resultID, "usage_state": model.FpUsageReported,
		}
	}
	stale, err := model.CompleteFpRunRequest(model.DB, id, 1, outcome(11, 0.5, 77))
	require.NoError(t, err)
	assert.False(t, stale, "a stale attempt cannot complete the row")
	row = read()
	assert.Equal(t, model.FpRunRequestStatusSent, row.Status)
	assert.Equal(t, 2, row.Attempts)
	assert.Equal(t, int64(310), row.SentAt)
	assert.Zero(t, row.InputTokens)
	assert.Zero(t, row.CostUsd)
	assert.Zero(t, row.ResultId)

	done, err := model.CompleteFpRunRequest(model.DB, id, 2, outcome(12, 0.25, 78))
	require.NoError(t, err)
	assert.True(t, done)
	row = read()
	assert.Equal(t, model.FpRunRequestStatusAnswered, row.Status)
	assert.Equal(t, 2, row.Attempts)
	assert.Equal(t, int64(12), row.InputTokens)
	assert.Equal(t, 0.25, row.CostUsd)
	assert.Equal(t, int64(78), row.ResultId)
}

// TestPhase2ModelQueries runs the phase-2 model functions whose SQL differs
// most between databases: the run, request, status, incident, budget,
// notice, passive, framing, audit target and audit account functions, the
// transparency log and batch lifecycle queries, and keys that MySQL's
// default collations compare as equal.
func TestPhase2ModelQueries(t *testing.T) {
	useTestDatabase(t)
	now := int64(1_800_000_000)

	t.Run("audit targets", func(t *testing.T) {
		target := model.FpAuditTarget{ModelKey: "model-a", Enabled: true}
		require.NoError(t, model.CreateFpAuditTarget(&target))
		assert.Equal(t, "model-a", target.PublicName)
		key, params := fpMessageKey(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: "model-b", PublicName: "model-a"}))
		assert.Equal(t, model.ErrFpAuditTargetPublicNameTaken.Key, key, "public names are unique")
		assert.Equal(t, map[string]any{"name": "model-a"}, params)
		require.NoError(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: "model-b", PublicName: "public-b"}))
		require.NoError(t, model.UpdateFpAuditTarget(target.Id, map[string]any{"public_name": "", "family": "vendor"}))
		got, err := model.GetFpAuditTarget(target.Id)
		require.NoError(t, err)
		assert.Equal(t, "model-a", got.PublicName)
		assert.Equal(t, "vendor", got.Family)
		require.NoError(t, model.UpdateFpAuditTarget(target.Id, map[string]any{"family": "vendor"}), "an unchanged row is no error")
		assert.ErrorIs(t, model.UpdateFpAuditTarget(999, map[string]any{"family": "x"}), gorm.ErrRecordNotFound)
		byName, err := model.GetFpAuditTargetByPublicName("public-b")
		require.NoError(t, err)
		require.NotNil(t, byName)
		missing, err := model.GetFpAuditTargetByModel("model-z")
		require.NoError(t, err)
		assert.Nil(t, missing)
		enabled, err := model.ListFpAuditTargets(true)
		require.NoError(t, err)
		require.Len(t, enabled, 1)
		all, err := model.ListFpAuditTargets(false)
		require.NoError(t, err)
		assert.Len(t, all, 2)

		run := model.FpRun{Kind: model.FpRunKindE2E, ModelKey: "model-a", AuditTargetId: target.Id}
		require.NoError(t, model.CreateFpRun(&run))
		key, params = fpMessageKey(t, model.DeleteFpAuditTarget(target.Id))
		assert.Equal(t, model.ErrFpAuditTargetBusy.Key, key)
		assert.Equal(t, target.Id, params["id"])
		cancelled, err := model.CancelFpRun(run.Id, "cancelled")
		require.NoError(t, err)
		require.True(t, cancelled)
		cancelled, err = model.CancelFpRun(run.Id, "cancelled")
		require.NoError(t, err)
		assert.False(t, cancelled, "a finished run is not cancelled again")
		status, err := model.GetFpModelStatus("model-a", model.FpPathE2E)
		require.NoError(t, err)
		assert.Nil(t, status, "a cancel creates no status row for a model never audited")
		require.NoError(t, model.DeleteFpAuditTarget(target.Id))
		_, err = model.GetFpAuditTarget(target.Id)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
		err = model.CreateFpRun(&model.FpRun{Kind: model.FpRunKindE2E, ModelKey: "model-a", AuditTargetId: target.Id})
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound, "a run of a deleted target is refused")
		require.NoError(t, model.DeleteFpAuditTarget(target.Id), "deleting a missing target is no error")
	})

	t.Run("runs and requests", func(t *testing.T) {
		run := model.FpRun{Kind: model.FpRunKindConfirm, Path: model.FpPathE2E, ModelKey: "model-r",
			NetworkPolicy: model.FpNetworkPolicyPublic, BatchIds: `["kbf_1","kbf%x"]`}
		require.NoError(t, model.CreateFpRun(&run))
		active, err := model.HasActiveFpRuns([]string{model.FpRunKindConfirm})
		require.NoError(t, err)
		assert.True(t, active)
		claimed, err := model.ClaimPendingFpRun(model.DB, run.Id, now)
		require.NoError(t, err)
		require.True(t, claimed)
		claimed, err = model.ClaimPendingFpRun(model.DB, run.Id, now)
		require.NoError(t, err)
		assert.False(t, claimed)
		require.NoError(t, model.TouchFpRun(run.Id, now+5, func(stored string) (string, error) {
			assert.Empty(t, stored, "the update reads the stored progress")
			return `{"sent":1}`, nil
		}))
		touched, err := model.GetFpRun(run.Id)
		require.NoError(t, err)
		assert.Equal(t, [2]any{now + 5, `{"sent":1}`}, [2]any{touched.HeartbeatAt, touched.Progress})

		rows := []model.FpRunRequest{
			{RunId: run.Id, Seq: 1, Layer: "l1", DueAt: now + 10},
			{RunId: run.Id, Seq: 2, Layer: "kbf", DueAt: now + 5},
			{RunId: run.Id, Seq: 3, Layer: "lineup", DueAt: now + 1, Conditional: true},
			{RunId: run.Id, Seq: 4, Layer: "fc", DueAt: now + 900},
		}
		require.NoError(t, model.InsertFpRunRequests(model.DB, rows))
		due, err := model.ListDueFpRunRequests([]int64{run.Id}, now+60, 10)
		require.NoError(t, err)
		require.Len(t, due, 2)
		assert.Equal(t, []int{2, 1}, []int{due[0].Seq, due[1].Seq}, "due order, spares left out")
		activated, err := model.ActivateFpRunRequest(rows[2].Id, now+2)
		require.NoError(t, err)
		require.True(t, activated)
		due, err = model.ListDueFpRunRequests([]int64{run.Id}, now+60, 1)
		require.NoError(t, err)
		require.Len(t, due, 1)
		assert.Equal(t, 3, due[0].Seq)
		child := model.FpRunRequest{RunId: run.Id, ParentSeq: 3, Seq: 1, Layer: "lineup", SlotRole: model.FpSlotRoleReference}
		require.NoError(t, model.InsertSentFpRunRequestChild(model.DB, &child))
		assert.Equal(t, model.FpRunRequestStatusSent, child.Status)
		require.Error(t, model.InsertSentFpRunRequestChild(model.DB, &model.FpRunRequest{RunId: run.Id, ParentSeq: 3, Seq: 1}), "child seqs are unique")
		stale, err := model.ListStaleFpRunRequests([]int64{run.Id}, child.SentAt+1)
		require.NoError(t, err)
		require.Len(t, stale, 1)
		all, err := model.ListFpRunRequests(run.Id)
		require.NoError(t, err)
		assert.Len(t, all, 5)

		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			if err := model.AddFpRunUsage(tx, run.Id, model.FpRunUsageDelta{Tokens: 100, CostUsd: 0.5, RefTokens: 7, RefCostUsd: 0.25, ProbesSent: 2}); err != nil {
				return err
			}
			if err := model.AddFpRunUsage(tx, run.Id, model.FpRunUsageDelta{Tokens: 1, CostUsd: 0.25, ProbesSent: 1}); err != nil {
				return err
			}
			skipped, err := model.SkipPlannedFpRunRequests(tx, run.Id)
			assert.Equal(t, int64(4), skipped)
			return err
		}))
		require.Error(t, model.AddFpRunUsage(model.DB, run.Id, model.FpRunUsageDelta{CostUsd: math.NaN()}))
		got, err := model.GetFpRun(run.Id)
		require.NoError(t, err)
		assert.Equal(t, int64(101), got.TokensUsed)
		assert.Equal(t, 0.75, got.CostEstimate)
		assert.Equal(t, int64(7), got.RefTokensUsed)
		assert.Equal(t, 0.25, got.RefCostUsd)
		assert.Equal(t, 3, got.ProbesSent)
		assert.Equal(t, now+5, got.HeartbeatAt)

		count, err := model.CountUnloggedFpRunsUsingBatch("kbf%x")
		require.NoError(t, err)
		assert.Equal(t, int64(1), count)
		count, err = model.CountUnloggedFpRunsUsingBatch("kbf_x")
		require.NoError(t, err)
		assert.Zero(t, count, "LIKE wildcards in a batch id match only themselves")
		count, err = model.CountUnloggedFpRunsUsingBatch("kbf")
		require.NoError(t, err)
		assert.Zero(t, count, "a batch id matches whole ids only")

		require.NoError(t, model.UpdateFpRun(run.Id, map[string]any{"status": model.FpRunStatusSucceeded, "result": "PASS", "finished_at": now + 100}))
		lab := model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: "model-r", Status: model.FpRunStatusSucceeded,
			Result: "PASS", FinishedAt: now + 50, NetworkPolicy: model.FpNetworkPolicyLab, TriggerKind: model.FpTriggerEval, MethodVersion: "v9", ProbesSent: 3}
		require.NoError(t, model.CreateFpRun(&lab))
		forState, err := model.ListFpRunsForState("model-r", model.FpPathE2E, now)
		require.NoError(t, err)
		require.Len(t, forState, 1, "lab runs never reach public state")
		assert.Equal(t, run.Id, forState[0].Id)
		between, err := model.ListFpRunsFinishedBetween([]string{model.FpRunKindConfirm}, now, now+101)
		require.NoError(t, err)
		assert.Len(t, between, 1)
		unlogged, err := model.ListUnloggedFinishedFpRuns(10)
		require.NoError(t, err)
		require.Len(t, unlogged, 1)
		assert.Equal(t, run.Id, unlogged[0].Id)
		evals, err := model.ListFpEvalRuns("model-r", "v9")
		require.NoError(t, err)
		require.Len(t, evals, 1)
		counts, err := model.CountFpRunsByKindStatus([]string{model.FpRunKindConfirm, model.FpRunKindE2E}, nil)
		require.NoError(t, err)
		assert.Equal(t, int64(1), counts[model.FpRunKindConfirm][model.FpRunStatusSucceeded])
		byStatus, err := model.ListFpRunsByStatus([]string{model.FpRunKindE2E}, []string{model.FpRunStatusSucceeded}, 0)
		require.NoError(t, err)
		assert.Len(t, byStatus, 1)

		deleted, err := model.DeleteFpRunRequestsOfRunsFinishedBefore(now+1000, 100)
		require.NoError(t, err)
		assert.Zero(t, deleted, "requests of a run waiting for its log entry are kept")
		require.NoError(t, model.UpdateFpRun(run.Id, map[string]any{"log_index": int64(5)}))
		deleted, err = model.DeleteFpRunRequestsOfRunsFinishedBefore(now+1000, 2)
		require.NoError(t, err)
		assert.Equal(t, int64(2), deleted)
		deleted, err = model.DeleteFpRunRequestsOfRunsFinishedBefore(now+1000, 100)
		require.NoError(t, err)
		assert.Equal(t, int64(3), deleted)
	})

	t.Run("status, incidents, budget and notices", func(t *testing.T) {
		var first, second *model.FpModelStatus
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			if first, err = model.LockFpModelStatus(tx, "model-s", model.FpPathE2E); err != nil {
				return err
			}
			first.State = "consistent"
			first.Reason = model.FpModelStatusReasonBaselineStale
			return model.SaveFpModelStatusTx(tx, first)
		}))
		assert.Equal(t, int64(-1), first.StateLogIndex)
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			second, err = model.LockFpModelStatus(tx, "model-s", model.FpPathE2E)
			return err
		}))
		assert.Equal(t, first.Id, second.Id)
		assert.Equal(t, "consistent", second.State)
		status, err := model.GetFpModelStatus("model-s", model.FpPathE2E)
		require.NoError(t, err)
		assert.Equal(t, model.FpModelStatusReasonBaselineStale, status.Reason)
		none, err := model.GetFpModelStatus("model-s", model.FpPathChannel)
		require.NoError(t, err)
		assert.Nil(t, none)
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			_, err := model.LockFpModelStatus(tx, "model-s", model.FpPathChannel)
			return err
		}))
		statuses, err := model.ListFpModelStatuses()
		require.NoError(t, err)
		var paths []string
		for _, st := range statuses {
			if st.ModelKey == "model-s" {
				paths = append(paths, st.Path)
			}
		}
		assert.Equal(t, []string{model.FpPathChannel, model.FpPathE2E}, paths, "ordered by model and path")

		incident := model.FpIncident{ModelKey: "model-s"}
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			if err := model.CreateFpIncidentTx(tx, &incident); err != nil {
				return err
			}
			if err := model.AppendFpIncidentActionTx(tx, incident.Id, map[string]any{"action": "confirm", "run_id": 3}); err != nil {
				return err
			}
			return model.AppendFpIncidentActionTx(tx, incident.Id, map[string]any{"action": "notice"})
		}))
		got, err := model.GetFpIncident(incident.Id)
		require.NoError(t, err)
		var actions []map[string]any
		require.NoError(t, common.UnmarshalJsonStr(string(got.Actions), &actions))
		assert.Len(t, actions, 2)
		latest, err := model.GetLatestFpIncident("model-s")
		require.NoError(t, err)
		assert.Equal(t, incident.Id, latest.Id)
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			resolved, err := model.ResolveFpIncidentTx(tx, incident.Id, now)
			assert.True(t, resolved)
			if err != nil {
				return err
			}
			resolved, err = model.ResolveFpIncidentTx(tx, incident.Id, now+1)
			assert.False(t, resolved)
			if err != nil {
				return err
			}
			recovered, err := model.MarkFpIncidentRecoveredTx(tx, incident.Id, now)
			assert.True(t, recovered)
			return err
		}))
		incidents, total, err := model.ListFpIncidents("model-s", 0, 10)
		require.NoError(t, err)
		assert.Equal(t, int64(1), total)
		require.Len(t, incidents, 1)
		assert.Equal(t, incident.Id, incidents[0].Id)

		for range 2 {
			require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
				day, err := model.LockFpBudgetDay(tx, now-now%86400, model.FpBudgetPoolE2E)
				if err != nil {
					return err
				}
				day.SpentTokens += 10
				day.SpentUsd += 0.5
				return model.SaveFpBudgetDayTx(tx, day)
			}))
		}
		days, err := model.ListFpBudgetDays(now-86400, now)
		require.NoError(t, err)
		require.Len(t, days, 1)
		assert.Equal(t, int64(20), days[0].SpentTokens)
		assert.Equal(t, 1.0, days[0].SpentUsd)

		long := "model:" + strings.Repeat("m", 200)
		for _, subject := range []string{"origin:api.example.com", long} {
			isDue, err := model.DueFpAdminNotice("audit_stopped", subject, now, 3600)
			require.NoError(t, err)
			assert.True(t, isDue)
			require.NoError(t, model.MarkFpAdminNotice("audit_stopped", subject, now, "run 1"))
			isDue, err = model.DueFpAdminNotice("audit_stopped", subject, now+60, 3600)
			require.NoError(t, err)
			assert.False(t, isDue)
			require.NoError(t, model.MarkFpAdminNotice("audit_stopped", subject, now+3600, "run 2"))
			isDue, err = model.DueFpAdminNotice("audit_stopped", subject, now+7200, 3600)
			require.NoError(t, err)
			assert.True(t, isDue)
		}
		var notices []model.FpAdminNotice
		require.NoError(t, model.DB.Order("id").Find(&notices).Error)
		require.Len(t, notices, 2)
		assert.Equal(t, int64(2), notices[1].SentCount)
		assert.Equal(t, "run 2", notices[1].LastDetail)
		assert.True(t, strings.HasPrefix(notices[1].Subject, "sha256:"))
		assert.Len(t, notices[1].Subject, 71)
	})

	t.Run("passive and framings", func(t *testing.T) {
		key := model.FpPassiveStatKey{BucketHour: 3600, NodeId: "node-1", ChannelId: 7, ModelKey: "model-p"}
		for range 3 {
			require.NoError(t, model.MergeFpPassiveStat(key, func(row *model.FpPassiveStat) error {
				row.N += 2
				row.NStream++
				return nil
			}, now))
		}
		readStats := func(key model.FpPassiveStatKey) []model.FpPassiveStat {
			var stats []model.FpPassiveStat
			require.NoError(t, model.DB.Where("bucket_hour = ? AND node_id = ? AND channel_id = ? AND model_key = ?",
				key.BucketHour, key.NodeId, key.ChannelId, key.ModelKey).Find(&stats).Error)
			return stats
		}
		stats := readStats(key)
		require.Len(t, stats, 1)
		assert.Equal(t, int64(6), stats[0].N)
		assert.Equal(t, int64(3), stats[0].NStream)
		assert.Equal(t, now, stats[0].UpdatedAt)

		// Two nodes sharing a name merge the same new key at once: both
		// deltas land in one row (on MySQL, locking reads of the missing row
		// used to deadlock the two inserts and lose one merge).
		fresh := model.FpPassiveStatKey{BucketHour: 7200, NodeId: "node-1", ChannelId: 7, ModelKey: "model-p"}
		if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			// Two idle connections, so that neither merge waits for a dial
			// while the other runs (the SQLite test database has one).
			first, second := model.DB.Begin(), model.DB.Begin()
			require.NoError(t, errors.Join(first.Error, second.Error))
			require.NoError(t, errors.Join(first.Rollback().Error, second.Rollback().Error))
		}
		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() {
				<-start
				errs[i] = model.MergeFpPassiveStat(fresh, func(row *model.FpPassiveStat) error {
					row.N += int64(i + 1)
					return nil
				}, now)
			})
		}
		close(start)
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		stats = readStats(fresh)
		require.Len(t, stats, 1)
		assert.Equal(t, int64(3), stats[0].N)
		require.Error(t, model.MergeFpPassiveStat(fresh, func(*model.FpPassiveStat) error { return errors.New("refused") }, now))
		stats = readStats(fresh)
		require.Len(t, stats, 1)
		assert.Equal(t, int64(3), stats[0].N, "a failed apply changes nothing")
		require.Error(t, model.MergeFpPassiveStat(model.FpPassiveStatKey{BucketHour: 7200, NodeId: "node-1", ModelKey: "model-q"},
			func(*model.FpPassiveStat) error { return errors.New("refused") }, now))
		assert.Empty(t, readStats(model.FpPassiveStatKey{BucketHour: 7200, NodeId: "node-1", ModelKey: "model-q"}),
			"a failed first merge leaves no row")

		for _, alarm := range []model.FpPassiveAlarm{
			{ModelKey: "model-p", ChannelId: 7, Detector: "latency", Flag: "latency_unstable", ExpiresAt: now + 100, CreatedAt: now - 50},
			{ModelKey: "model-p", ChannelId: 8, Detector: "latency", Flag: "latency_unstable", ExpiresAt: now + 100, CreatedAt: now - 80},
			{ModelKey: "model-p", ChannelId: 7, Detector: "usage", Flag: "usage_missing", ExpiresAt: now + 100, CreatedAt: now - 10},
			{ModelKey: "model-p", ChannelId: 7, Detector: "token", ExpiresAt: now + 100, CreatedAt: now - 5, Action: model.FpPassiveActionConfirmEnqueued},
			{ModelKey: "model-p", ChannelId: 7, Detector: "cache", Flag: "prompt_cache_absent", ExpiresAt: now - 1, CreatedAt: now - 900},
		} {
			require.NoError(t, model.CreateFpPassiveAlarm(&alarm))
		}
		flags, err := model.ListActiveFpPassiveFlags("model-p", now)
		require.NoError(t, err)
		assert.Equal(t, []model.FpPassiveFlag{{Name: "latency_unstable", Since: now - 80}, {Name: "usage_missing", Since: now - 10}}, flags)
		open, err := model.OpenFpPassiveAlarm("model-p", 7, "latency", now)
		require.NoError(t, err)
		require.NotNil(t, open)
		require.NoError(t, model.RefreshFpPassiveAlarm(open.Id, map[string]any{"last_seen_at": now, "p_value": 0.001}))
		require.Error(t, model.RefreshFpPassiveAlarm(open.Id, map[string]any{"p_value": math.NaN()}))
		require.NoError(t, model.SetFpPassiveAlarmAction(open.Id, model.FpPassiveActionConfirmJoined, 9))
		confirms, err := model.CountFpPassiveConfirmsSince(now - 60)
		require.NoError(t, err)
		assert.Equal(t, int64(1), confirms)
		last, err := model.LastFpPassiveConfirm("model-p")
		require.NoError(t, err)
		require.NotNil(t, last)
		assert.Equal(t, "token", last.Detector)
		alarms, total, err := model.ListFpPassiveAlarms(model.FpPassiveAlarmFilter{ModelKey: "model-p", Detector: "latency"}, 0, 1)
		require.NoError(t, err)
		assert.Equal(t, int64(2), total)
		assert.Len(t, alarms, 1)
		deleted, err := model.DeleteFpPassiveAlarmsBefore(now)
		require.NoError(t, err)
		assert.Equal(t, int64(1), deleted)

		for i := range 2 {
			framing := model.FpTokenFraming{ReferenceId: 4, ModelKey: "model-p", Method: "chat_measured", Data: fmt.Sprintf(`{"samples":%d}`, i)}
			require.NoError(t, model.ActivateFpTokenFraming(&framing))
		}
		active, err := model.GetActiveFpTokenFraming(4)
		require.NoError(t, err)
		require.NotNil(t, active)
		assert.Equal(t, `{"samples":1}`, active.Data)
		framings, err := model.ListFpTokenFramings("model-p")
		require.NoError(t, err)
		require.Len(t, framings, 2)
		assert.Equal(t, model.FpTokenFramingStatusSuperseded, framings[1].Status)
	})

	t.Run("audit accounts", func(t *testing.T) {
		newAccount := func(name string) (*model.User, *model.Token, *model.FpAuditAccount) {
			user := &model.User{Username: name, DisplayName: name, Group: "audit", Role: common.RoleCommonUser, Status: common.UserStatusEnabled}
			token := &model.Token{Name: name, Key: strings.Repeat(name[len(name)-1:], 48), Status: common.TokenStatusEnabled, Group: "audit"}
			return user, token, &model.FpAuditAccount{AccountGroup: "audit", TokenGroup: "audit", TokenKeyEnc: "sealed"}
		}
		user, token, account := newAccount("fpaudit1")
		require.NoError(t, model.CreateFpAuditAccount(user, token, account))
		assert.Equal(t, user.Id, account.UserId)
		assert.Equal(t, token.Id, account.TokenId)
		assert.Equal(t, int64(1), account.UserAuthVersion)
		_, _, taken := newAccount("fpaudit2")
		user2, token2, _ := newAccount("fpaudit2")
		key, params := fpMessageKey(t, model.CreateFpAuditAccount(user2, token2, taken))
		assert.Equal(t, model.ErrFpAuditAccountGroupTaken.Key, key)
		assert.Equal(t, "audit", params["group"])

		// A rotation whose new user cannot be created reports that failure,
		// not the group refusal, and leaves the old account active.
		dupUser, dupToken, dupAccount := newAccount("fpaudit1")
		dupToken.Key = strings.Repeat("d", 48)
		_, _, err := model.RotateFpAuditAccount(account.Id, dupUser, dupToken, dupAccount, now)
		require.Error(t, err)
		var message *common.Message
		assert.False(t, errors.As(err, &message), "the duplicate username is reported as it is: %v", err)
		stillActive, err := model.GetActiveFpAuditAccount("audit")
		require.NoError(t, err)
		require.NotNil(t, stillActive)
		assert.Equal(t, account.Id, stillActive.Id)

		user3, token3, replacement := newAccount("fpaudit3")
		oldToken, oldUser, err := model.RotateFpAuditAccount(account.Id, user3, token3, replacement, now)
		require.NoError(t, err)
		assert.Equal(t, token.Id, oldToken)
		assert.Equal(t, user.Id, oldUser)
		old, err := model.GetFpAuditAccount(account.Id)
		require.NoError(t, err)
		assert.Equal(t, model.FpAuditAccountStatusRetired, old.Status)
		assert.Nil(t, old.ActiveGroup)
		assert.Equal(t, "", old.TokenKeyEnc)
		assert.Equal(t, replacement.Id, old.ReplacedBy)
		active, err := model.GetActiveFpAuditAccount("audit")
		require.NoError(t, err)
		require.NotNil(t, active)
		assert.Equal(t, replacement.Id, active.Id)
		require.NoError(t, model.UpdateFpAuditAccountCheck(active.Id, "ok", now))
		_, _, err = model.RetireFpAuditAccount(account.Id, now)
		require.Error(t, err, "a retired account cannot be retired again")
		tokenID, userID, err := model.RetireFpAuditAccount(replacement.Id, now)
		require.NoError(t, err)
		assert.Equal(t, token3.Id, tokenID)
		assert.Equal(t, user3.Id, userID)
		active, err = model.GetActiveFpAuditAccount("audit")
		require.NoError(t, err)
		assert.Nil(t, active)
		accounts, err := model.ListFpAuditAccounts()
		require.NoError(t, err)
		assert.Len(t, accounts, 2)
	})

	t.Run("transparency log and batches", func(t *testing.T) {
		state, err := model.GetFpLogState(model.DB)
		require.NoError(t, err)
		assert.Nil(t, state)
		created, err := model.CreateFpLogState(model.DB, &model.FpLogState{Origin: "log.example.org"})
		require.NoError(t, err)
		assert.True(t, created)
		created, err = model.CreateFpLogState(model.DB, &model.FpLogState{Origin: "other"})
		require.NoError(t, err)
		assert.False(t, created)
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			locked, err := model.LockFpLogState(tx)
			if err != nil {
				return err
			}
			assert.Equal(t, "log.example.org", locked.Origin)
			for i := range 3 {
				if err := model.InsertFpLogEntry(tx, &model.FpLogEntry{LogIndex: int64(i), Type: "audit",
					CanonicalJSON: model.LongText(strings.Repeat("x", 10)), Subject: fmt.Sprintf("run:%d", i), ModelKey: "model-l"}); err != nil {
					return err
				}
			}
			if err := model.InsertFpLogHashes(tx, []model.FpLogHash{{StorageIndex: 0, Hash: "aa"}, {StorageIndex: 1, Hash: "bb"}}); err != nil {
				return err
			}
			return model.AdvanceFpLogState(tx, 0, 3, "cc", now)
		}))
		err = model.AdvanceFpLogState(model.DB, 0, 4, "dd", now)
		assert.ErrorIs(t, err, model.ErrFpLogConflict)
		assert.True(t, model.IsFpLogRetryable(err))
		assert.False(t, model.IsFpLogRetryable(errors.New("other")))
		hashes, err := model.ReadFpLogHashes(model.DB, []int64{0, 1, 2}, true)
		require.NoError(t, err)
		assert.Equal(t, map[int64]string{0: "aa", 1: "bb"}, hashes)
		has, err := model.HasFpLogEntryWithSubject(model.DB, "run:1")
		require.NoError(t, err)
		assert.True(t, has)
		entries, err := model.ListFpLogEntries(model.FpLogEntryFilter{From: 0, ModelKey: "model-l"}, 0, 25)
		require.NoError(t, err)
		assert.Len(t, entries, 2, "the byte limit stops before the third entry")
		entries, err = model.ListFpLogEntries(model.FpLogEntryFilter{From: 1, To: 3, Type: "audit"}, 0, 1)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "at least one entry")
		entry, err := model.GetFpLogEntry(2)
		require.NoError(t, err)
		assert.Equal(t, "run:2", entry.Subject)

		for _, size := range []int64{1, 3} {
			inserted, err := model.InsertFpCheckpoint(model.DB, &model.FpCheckpoint{TreeSize: size, RootHash: "r"})
			require.NoError(t, err)
			assert.True(t, inserted)
		}
		inserted, err := model.InsertFpCheckpoint(model.DB, &model.FpCheckpoint{TreeSize: 3})
		require.NoError(t, err)
		assert.False(t, inserted)
		latest, err := model.GetLatestFpCheckpoint()
		require.NoError(t, err)
		assert.Equal(t, int64(3), latest.TreeSize)
		checkpoints, err := model.ListFpCheckpoints(1, 10)
		require.NoError(t, err)
		assert.Len(t, checkpoints, 1)

		anchor := model.FpAnchor{CheckpointSize: 3, Kind: "rekor", Target: "https://rekor.example.org", Status: model.FpAnchorStatusPrepared, NextAttemptAt: now}
		createdAnchor, err := model.CreateFpAnchor(&anchor)
		require.NoError(t, err)
		assert.True(t, createdAnchor)
		createdAnchor, err = model.CreateFpAnchor(&model.FpAnchor{CheckpointSize: 3, Kind: "rekor", Target: "https://rekor.example.org"})
		require.NoError(t, err)
		assert.False(t, createdAnchor)
		dueAnchors, err := model.ListDueFpAnchors(model.FpAnchorStatusPrepared, now, 10)
		require.NoError(t, err)
		assert.Len(t, dueAnchors, 1)
		moved, err := model.UpdateFpAnchor(anchor.Id, model.FpAnchorStatusPrepared, map[string]any{"status": model.FpAnchorStatusConfirmed, "last_error": strings.Repeat("e", 300)})
		require.NoError(t, err)
		assert.True(t, moved)
		moved, err = model.UpdateFpAnchor(anchor.Id, model.FpAnchorStatusPrepared, map[string]any{"status": model.FpAnchorStatusFailed})
		require.NoError(t, err)
		assert.False(t, moved)
		anchors, err := model.ListFpAnchors(0, 3, 10)
		require.NoError(t, err)
		require.Len(t, anchors, 1)
		assert.Equal(t, model.FpAnchorStatusConfirmed, anchors[0].Status)

		for _, batch := range []model.FpProbeBatch{
			{BatchId: "b-active", Layer: "kbf", ModelKey: "model-l", Status: model.FpBatchStatusActive, MaxUses: 2},
			{BatchId: "b-fallback", Layer: "kbf", ModelKey: "model-l", Status: model.FpBatchStatusActive},
			{BatchId: "b-draft", Layer: "kbf", ModelKey: "model-l", Status: model.FpBatchStatusDraft},
		} {
			require.NoError(t, model.CreateFpProbeBatch(model.DB, &batch))
		}
		uses := func(batchID string, fallback int) []bool {
			var results []bool
			for range 3 {
				ok, err := model.IncrementFpProbeBatchUses(model.DB, batchID, fallback)
				require.NoError(t, err)
				results = append(results, ok)
			}
			return results
		}
		assert.Equal(t, []bool{true, true, false}, uses("b-active", 10), "the committed max_uses wins")
		assert.Equal(t, []bool{true, false, false}, uses("b-fallback", 1), "the fallback applies without one")
		_, err = model.IncrementFpProbeBatchUses(model.DB, "b-active", 0)
		require.Error(t, err)
		activeCount, err := model.CountActiveFpProbeBatches("model-l", "kbf", nil)
		require.NoError(t, err)
		assert.Equal(t, int64(2), activeCount)
		activeCount, err = model.CountActiveFpProbeBatches("model-l", "kbf", []string{"b-active", "b-draft"})
		require.NoError(t, err)
		assert.Equal(t, int64(1), activeCount)
		activeCount, err = model.CountActiveFpProbeBatches("model-l", "kbf", []string{})
		require.NoError(t, err)
		assert.Zero(t, activeCount)
		discarded, err := model.DiscardFpDraftBatch(model.DB, "b-draft")
		require.NoError(t, err)
		assert.True(t, discarded)
		discarded, err = model.DiscardFpDraftBatch(model.DB, "b-active")
		require.NoError(t, err)
		assert.False(t, discarded)
		drafts, err := model.ListFpProbeBatchesByStatus(model.FpBatchStatusDiscarded, 0)
		require.NoError(t, err)
		require.Len(t, drafts, 1)
		assert.Equal(t, "b-draft", drafts[0].BatchId)
	})

	// MySQL's default collations compare keys that differ only in case,
	// accents, compatibility forms or trailing spaces as equal. A second
	// audit target with such a model key or public name is refused on
	// every database (the targets would share their rows in the phase-1
	// tables keyed by model_key on MySQL); every other lookup by a model key
	// or a group is exact on every database.
	t.Run("keys that differ only in case or accents", func(t *testing.T) {
		target := model.FpAuditTarget{ModelKey: "Vendor/Model-C", PublicName: "Model-C"}
		require.NoError(t, model.CreateFpAuditTarget(&target))
		modelTaken := map[string]any{"model": "Vendor/Model-C"}
		nameTaken := map[string]any{"name": "Model-C"}
		for _, c := range []struct {
			modelKey, publicName, key string
			params                    map[string]any
		}{
			{"vendor/model-c", "other", model.ErrFpAuditTargetModelTaken.Key, modelTaken},
			{"Vendor/Mödel-C", "other", model.ErrFpAuditTargetModelTaken.Key, modelTaken},
			{"Vendor/Model-C ", "other", model.ErrFpAuditTargetModelTaken.Key, modelTaken},
			{"Ｖendor/Model-C", "other", model.ErrFpAuditTargetModelTaken.Key, modelTaken},
			{"Vendor/Model-C\u200b", "other", model.ErrFpAuditTargetModelTaken.Key, modelTaken},
			{"vendor/other", "MODEL-C", model.ErrFpAuditTargetPublicNameTaken.Key, nameTaken},
			{"vendor/other", "Modèl-C ", model.ErrFpAuditTargetPublicNameTaken.Key, nameTaken},
			{"model-c", "", model.ErrFpAuditTargetPublicNameTaken.Key, nameTaken},
		} {
			key, params := fpMessageKey(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: c.modelKey, PublicName: c.publicName}))
			assert.Equal(t, [2]any{c.key, c.params}, [2]any{key, params}, "%q / %q", c.modelKey, c.publicName)
		}
		other := model.FpAuditTarget{ModelKey: "Vendor/Model_C", PublicName: "Model_C"}
		require.NoError(t, model.CreateFpAuditTarget(&other), "another punctuation is another key")
		key, params := fpMessageKey(t, model.UpdateFpAuditTarget(other.Id, map[string]any{"model_key": "VENDOR/MODEL-C"}))
		assert.Equal(t, [2]any{model.ErrFpAuditTargetModelTaken.Key, modelTaken}, [2]any{key, params})
		key, params = fpMessageKey(t, model.UpdateFpAuditTarget(other.Id, map[string]any{"public_name": "model-c"}))
		assert.Equal(t, [2]any{model.ErrFpAuditTargetPublicNameTaken.Key, nameTaken}, [2]any{key, params})
		for _, fields := range []map[string]any{
			{"public_name_fold": "x"}, {"PublicNameFold": "x"}, {"model_key": "Vendor/Model-E", "ModelKey": "Vendor/Model-F"}, {"no_such_column": "x"},
		} {
			require.Error(t, model.UpdateFpAuditTarget(other.Id, fields), "%v", fields)
		}
		require.NoError(t, model.UpdateFpAuditTarget(target.Id, map[string]any{"public_name": "MODEL-C"}),
			"a target may change the case of its own name")
		// A rename, its key named by column or by field, moves both folds:
		// the new names are found and taken, the old ones are free.
		require.NoError(t, model.UpdateFpAuditTarget(other.Id, map[string]any{"ModelKey": "Vendor/Model-D", "public_name": "Model-D"}))
		renamedByModel, err := model.GetFpAuditTargetByModel("Vendor/Model-D")
		require.NoError(t, err)
		require.NotNil(t, renamedByModel)
		renamedByName, err := model.GetFpAuditTargetByPublicName("Model-D")
		require.NoError(t, err)
		require.NotNil(t, renamedByName)
		assert.Equal(t, [2]int64{other.Id, other.Id}, [2]int64{renamedByModel.Id, renamedByName.Id})
		key, params = fpMessageKey(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: "vendor/model-d", PublicName: "x1"}))
		assert.Equal(t, [2]any{model.ErrFpAuditTargetModelTaken.Key, map[string]any{"model": "Vendor/Model-D"}}, [2]any{key, params})
		require.NoError(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: "vendor/model_c", PublicName: "model_c"}),
			"the folds of the old names are free")
		for _, c := range []struct {
			modelKey, publicName string
			found                bool
		}{
			{"Vendor/Model-C", "MODEL-C", true},
			{"vendor/model-c", "Model-C", false},
			{"Vendor/Model-C ", "MODEL-C ", false},
		} {
			byModel, err := model.GetFpAuditTargetByModel(c.modelKey)
			require.NoError(t, err)
			byName, err := model.GetFpAuditTargetByPublicName(c.publicName)
			require.NoError(t, err)
			assert.Equal(t, [2]bool{c.found, c.found}, [2]bool{byModel != nil, byName != nil}, "%q / %q", c.modelKey, c.publicName)
		}

		// One active audit account per group, and VIP is not vip.
		accounts := map[string]int64{}
		for i, group := range []string{"VIP", "vip", "vip "} {
			name := fmt.Sprintf("fpcase%d", i)
			user := &model.User{Username: name, DisplayName: name, Group: group, Role: common.RoleCommonUser, Status: common.UserStatusEnabled}
			token := &model.Token{Name: name, Key: strings.Repeat(string(rune('e'+i)), 48), Status: common.TokenStatusEnabled, Group: group}
			account := &model.FpAuditAccount{AccountGroup: group, TokenGroup: group, TokenKeyEnc: "sealed"}
			require.NoError(t, model.CreateFpAuditAccount(user, token, account), group)
			accounts[group] = account.Id
		}
		for _, group := range []string{"VIP", "vip", "vip ", "Vip"} {
			active, err := model.GetActiveFpAuditAccount(group)
			require.NoError(t, err)
			var id int64
			if active != nil {
				id = active.Id
			}
			assert.Equal(t, accounts[group], id, "%q", group)
		}

		// Passive alarms, framings and log entries of Model-C, model-c and
		// "model-c " are kept apart.
		for _, alarm := range []model.FpPassiveAlarm{
			{ModelKey: "Model-C", ChannelId: 7, Detector: "latency", Flag: "latency_unstable", ExpiresAt: now + 100, CreatedAt: now - 50,
				Action: model.FpPassiveActionConfirmEnqueued},
			{ModelKey: "model-c ", ChannelId: 7, Detector: "latency", Flag: "prompt_cache_absent", ExpiresAt: now + 100, CreatedAt: now - 45},
			{ModelKey: "model-c", ChannelId: 7, Detector: "latency", Flag: "usage_missing", ExpiresAt: now + 100, CreatedAt: now - 40},
		} {
			require.NoError(t, model.CreateFpPassiveAlarm(&alarm))
		}
		open, err := model.OpenFpPassiveAlarm("Model-C", 7, "latency", now)
		require.NoError(t, err)
		require.NotNil(t, open)
		assert.Equal(t, "Model-C", open.ModelKey)
		for _, column := range []string{"model_key", "ModelKey", "ModelKeyHash"} {
			require.Error(t, model.RefreshFpPassiveAlarm(open.Id, map[string]any{column: "model-c"}), column)
		}
		flags, err := model.ListActiveFpPassiveFlags("model-c", now)
		require.NoError(t, err)
		assert.Equal(t, []model.FpPassiveFlag{{Name: "usage_missing", Since: now - 40}}, flags)
		last, err := model.LastFpPassiveConfirm("model-c")
		require.NoError(t, err)
		assert.Nil(t, last)
		alarms, total, err := model.ListFpPassiveAlarms(model.FpPassiveAlarmFilter{ModelKey: "model-c "}, 0, 10)
		require.NoError(t, err)
		assert.Equal(t, int64(1), total)
		require.Len(t, alarms, 1)
		assert.Equal(t, "prompt_cache_absent", alarms[0].Flag)

		for i, modelKey := range []string{"Model-C", "model-c"} {
			require.NoError(t, model.ActivateFpTokenFraming(&model.FpTokenFraming{ReferenceId: int64(41 + i), ModelKey: modelKey, Method: "chat_measured"}))
		}
		framings, err := model.ListFpTokenFramings("model-c")
		require.NoError(t, err)
		require.Len(t, framings, 1)
		assert.Equal(t, int64(42), framings[0].ReferenceId)

		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			for i, modelKey := range []string{"Model-C", "model-c", ""} {
				if err := model.InsertFpLogEntry(tx, &model.FpLogEntry{LogIndex: int64(100 + i), Type: "audit",
					ModelKey: modelKey, Subject: fmt.Sprintf("run:%d", 100+i)}); err != nil {
					return err
				}
			}
			return nil
		}))
		var indexes []int64
		for _, filter := range []model.FpLogEntryFilter{
			{From: 100, ModelKey: "model-c"}, {From: 100, ModelKey: "MODEL-C"}, {From: 100, Subject: "RUN:100"}, {From: 100, Subject: "run:100 "},
		} {
			entries, err := model.ListFpLogEntries(filter, 0, 0)
			require.NoError(t, err)
			for _, entry := range entries {
				indexes = append(indexes, entry.LogIndex)
			}
		}
		assert.Equal(t, []int64{101}, indexes)
		latest, err := model.GetLatestFpLogEntry(model.DB, model.FpLogEntryFilter{Subject: "RUN:101"}, 0)
		require.NoError(t, err)
		assert.Nil(t, latest)
		latest, err = model.GetLatestFpLogEntry(model.DB, model.FpLogEntryFilter{ModelKey: "Model-C"}, 0)
		require.NoError(t, err)
		require.NotNil(t, latest)
		assert.Equal(t, int64(100), latest.LogIndex)

		// The phase-1 tables are read by exactly the model key, even where a
		// newer row of a key that differs only in case comes first under the
		// collation. Baselines, runs, incidents and batches can hold both
		// keys on every database; a status row or reference only one.
		audited := model.FpAuditTarget{ModelKey: "Case/Model-S"}
		require.NoError(t, model.CreateFpAuditTarget(&audited))
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			status, err := model.LockFpModelStatus(tx, "Case/Model-S", model.FpPathE2E)
			if err != nil {
				return err
			}
			status.State = "REJECT"
			return model.SaveFpModelStatusTx(tx, status)
		}))
		require.NoError(t, model.DeleteFpAuditTarget(audited.Id))
		require.NoError(t, model.SaveFpReference(&model.FpReference{ModelKey: "Case/Model-R", SourceType: SourceTypeOfficial}))
		referenceTaken := [2]any{model.ErrFpReferenceTaken.Key, map[string]any{"model": "Case/Model-R", "source": SourceTypeOfficial}}
		key, params = fpMessageKey(t, model.SaveFpReference(&model.FpReference{ModelKey: "Case/Model-R", SourceType: SourceTypeOfficial}))
		assert.Equal(t, referenceTaken, [2]any{key, params})
		// MySQL's unique index refuses a reference whose key differs only in
		// case (a phase-1 index); the refusal names the stored key.
		err = model.SaveFpReference(&model.FpReference{ModelKey: "CASE/Model-R", SourceType: SourceTypeOfficial})
		if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
			key, params = fpMessageKey(t, err)
			assert.Equal(t, referenceTaken, [2]any{key, params})
		} else {
			require.NoError(t, err)
		}
		var baselines [3]model.FpBaseline
		for i, b := range []model.FpBaseline{
			{ModelKey: "Case/Model-B", Status: model.FpBaselineStatusActive, LogIndex: 7},
			{ModelKey: "case/model-b", Status: model.FpBaselineStatusActive, LogIndex: 9},
			{ModelKey: "case/model-b", Status: model.FpBaselineStatusBuilding, LogIndex: model.FpLogIndexNone},
		} {
			b.SourceType = SourceTypeOfficial
			require.NoError(t, model.CreateFpBaseline(model.DB, &b))
			baselines[i] = b
		}
		var runIDs, incidentIDs []int64
		for _, modelKey := range []string{"Case/Model-S", "case/model-s"} {
			for _, run := range []model.FpRun{
				{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, Status: model.FpRunStatusSucceeded, Result: "PASS", FinishedAt: now,
					NetworkPolicy: model.FpNetworkPolicyPublic},
				{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, Status: model.FpRunStatusSucceeded, Result: "PASS", FinishedAt: now,
					NetworkPolicy: model.FpNetworkPolicyLab, TriggerKind: model.FpTriggerEval, MethodVersion: "v7"},
			} {
				run.ModelKey = modelKey
				require.NoError(t, model.CreateFpRun(&run))
				runIDs = append(runIDs, run.Id)
			}
			incident := model.FpIncident{ModelKey: modelKey}
			require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error { return model.CreateFpIncidentTx(tx, &incident) }))
			incidentIDs = append(incidentIDs, incident.Id)
		}
		// Pending and channel runs of both keys, the other key's always
		// newer: channel 5 is diagnosed for both keys under one trigger_ref,
		// channel 6 for the other key only.
		var pendingIDs, channelIDs []int64
		for _, modelKey := range []string{"Case/Model-S", "case/model-s"} {
			pending := model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: modelKey}
			require.NoError(t, model.CreateFpRun(&pending))
			pendingIDs = append(pendingIDs, pending.Id)
			channels := map[string][]int{"Case/Model-S": {5}, "case/model-s": {5, 6}}[modelKey]
			for _, channel := range channels {
				run := model.FpRun{Kind: model.FpRunKindChannel, ModelKey: modelKey, ChannelId: channel, Status: model.FpRunStatusSucceeded,
					TriggerKind: model.FpTriggerDaily, TriggerRef: "case-ref", CreatedAt: now, StartedAt: now, FinishedAt: now}
				require.NoError(t, model.CreateFpRun(&run))
				channelIDs = append(channelIDs, run.Id)
			}
		}
		// A channel diagnosed under both keys of another pair, the other
		// key's run first: MySQL's DISTINCT would keep only that spelling.
		for _, modelKey := range []string{"twin/model-t", "Twin/Model-T"} {
			run := model.FpRun{Kind: model.FpRunKindChannel, ModelKey: modelKey, ChannelId: 5, Status: model.FpRunStatusSucceeded,
				TriggerKind: model.FpTriggerDaily, TriggerRef: "twin-ref", CreatedAt: now, StartedAt: now, FinishedAt: now}
			require.NoError(t, model.CreateFpRun(&run))
		}
		require.NoError(t, model.DB.Create(&model.FpMethodVersion{Version: "Case-V1", Status: "superseded", Definition: "{}"}).Error)
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			active, err := model.ListActiveFpRunsOfModelTx(tx, "Case/Model-S", []string{model.FpRunKindE2E})
			require.NoError(t, err)
			require.Len(t, active, 1)
			assert.Equal(t, pendingIDs[0], active[0].Id)
			decided, err := model.GetLatestDecidedFpRunTx(tx, "Case/Model-S", model.FpRunKindE2E)
			require.NoError(t, err)
			require.NotNil(t, decided)
			assert.Equal(t, runIDs[0], decided.Id)
			forState, err := model.GetLatestFpRunForStateTx(tx, "Case/Model-S", model.FpPathE2E)
			require.NoError(t, err)
			require.NotNil(t, forState)
			assert.Equal(t, runIDs[0], forState.Id)
			channels, err := model.ListFpChannelIDsByTriggerRefTx(tx, "Case/Model-S", "case-ref")
			require.NoError(t, err)
			assert.Equal(t, []int{5}, channels)
			for _, modelKey := range []string{"Twin/Model-T", "twin/model-t"} {
				channels, err = model.ListFpChannelIDsByTriggerRefTx(tx, modelKey, "twin-ref")
				require.NoError(t, err)
				assert.Equal(t, []int{5}, channels, modelKey)
			}
			created, err := model.CountFpRunsCreatedBetweenTx(tx, model.FpRunKindChannel, "Case/Model-S", model.FpTriggerDaily, now, now+1)
			require.NoError(t, err)
			assert.Equal(t, int64(1), created)
			for _, diagnosingOnly := range []bool{false, true} {
				latest, err := model.ListLatestFpChannelRunsTx(tx, "Case/Model-S", diagnosingOnly, false)
				require.NoError(t, err)
				require.Len(t, latest, 1, "diagnosing only: %v", diagnosingOnly)
				assert.Equal(t, channelIDs[0], latest[0].Id, "diagnosing only: %v", diagnosingOnly)
			}
			latest, err := model.ListLatestFpChannelRunsTx(tx, "case/model-s", false, false)
			require.NoError(t, err)
			require.Len(t, latest, 2)
			assert.Equal(t, [2]int64{channelIDs[1], channelIDs[2]}, [2]int64{latest[0].Id, latest[1].Id})
			for version, found := range map[string]bool{"Case-V1": true, "case-v1": false, "Case-V1 ": false} {
				v, err := model.GetFpMethodVersionTx(tx, version)
				require.NoError(t, err)
				assert.Equal(t, found, v != nil, "%q", version)
			}
			return nil
		}))
		for _, batch := range []model.FpProbeBatch{
			{BatchId: "case-b1", Layer: "kbf", ModelKey: "Case/Model-B", Status: model.FpBatchStatusActive},
			{BatchId: "case-b2", Layer: "kbf", ModelKey: "case/model-b", Status: model.FpBatchStatusActive},
		} {
			require.NoError(t, model.CreateFpProbeBatch(model.DB, &batch))
		}

		status, err := model.GetFpModelStatus("Case/Model-S", model.FpPathE2E)
		require.NoError(t, err)
		require.NotNil(t, status)
		assert.Equal(t, "REJECT", status.State)
		status, err = model.GetFpModelStatus("case/model-s", model.FpPathE2E)
		require.NoError(t, err)
		assert.Nil(t, status)
		ref, err := model.GetFpReferenceByModelSource("case/model-r", SourceTypeOfficial)
		require.NoError(t, err)
		assert.Nil(t, ref)
		active, err := model.GetActiveFpBaseline("Case/Model-B", "")
		require.NoError(t, err)
		require.NotNil(t, active)
		assert.Equal(t, baselines[0].Id, active.Id)
		logged, err := model.GetLatestLoggedFpBaseline(model.DB, "Case/Model-B", SourceTypeOfficial, 0)
		require.NoError(t, err)
		require.NotNil(t, logged)
		assert.Equal(t, baselines[0].Id, logged.Id)
		byStatus, err := model.ListFpBaselinesByStatusTx(model.DB, "Case/Model-B", []string{model.FpBaselineStatusActive})
		require.NoError(t, err)
		require.Len(t, byStatus, 1)
		assert.Equal(t, baselines[0].Id, byStatus[0].Id)
		listed, total, err := model.ListFpBaselines("Case/Model-B", 0, 10)
		require.NoError(t, err)
		assert.Equal(t, int64(1), total)
		require.Len(t, listed, 1)
		assert.Equal(t, baselines[0].Id, listed[0].Id)
		forState, err := model.ListFpRunsForState("Case/Model-S", model.FpPathE2E, now)
		require.NoError(t, err)
		require.Len(t, forState, 1)
		assert.Equal(t, runIDs[0], forState[0].Id)
		evals, err := model.ListFpEvalRuns("Case/Model-S", "v7")
		require.NoError(t, err)
		require.Len(t, evals, 1)
		assert.Equal(t, runIDs[1], evals[0].Id)
		incident, err := model.GetLatestFpIncident("Case/Model-S")
		require.NoError(t, err)
		require.NotNil(t, incident)
		assert.Equal(t, incidentIDs[0], incident.Id)
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			locked, err := model.GetLatestFpIncidentTx(tx, "Case/Model-S", true)
			if err == nil {
				require.NotNil(t, locked)
				assert.Equal(t, incidentIDs[0], locked.Id)
			}
			return err
		}))
		incidents, total, err := model.ListFpIncidents("Case/Model-S", 0, 10)
		require.NoError(t, err)
		assert.Equal(t, int64(1), total)
		require.Len(t, incidents, 1)
		assert.Equal(t, incidentIDs[0], incidents[0].Id)
		for _, ids := range [][]string{nil, {"case-b1", "case-b2"}} {
			count, err := model.CountActiveFpProbeBatches("Case/Model-B", "kbf", ids)
			require.NoError(t, err)
			assert.Equal(t, int64(1), count, "%v", ids)
		}
		batches, total, err := model.ListFpProbeBatches(model.FpProbeBatchFilter{ModelKey: "Case/Model-B"}, 0, 10)
		require.NoError(t, err)
		assert.Equal(t, int64(1), total)
		require.Len(t, batches, 1)
		assert.Equal(t, "case-b1", batches[0].BatchId)
		batchIDs, err := model.ListFpProbeBatchIDsTx(model.DB, model.FpProbeBatchFilter{ModelKey: "case/model-b"})
		require.NoError(t, err)
		assert.Equal(t, []string{"case-b2"}, batchIDs)
		require.NoError(t, model.ActivateFpBaseline(baselines[2].Id, nil))
		for i, want := range []string{model.FpBaselineStatusActive, model.FpBaselineStatusSuperseded, model.FpBaselineStatusActive} {
			got, err := model.GetFpBaseline(baselines[i].Id)
			require.NoError(t, err)
			assert.Equal(t, want, got.Status, "an activation supersedes the baselines of its own key only (%d)", i)
		}

		// A target whose key differs only so from a key with a status row,
		// reference or baseline is refused, also after the target that
		// audited it was deleted: on MySQL the two keys would share the
		// rows. The same key is accepted again.
		for _, c := range []struct{ modelKey, other string }{
			{"case/model-s", "Case/Model-S"},
			{"CASE/MODEL-R", "Case/Model-R"},
			{"case/model-b ", "Case/Model-B"},
		} {
			key, params := fpMessageKey(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: c.modelKey}))
			assert.Equal(t, [2]any{model.ErrFpAuditTargetModelRecorded.Key, map[string]any{"model": c.modelKey, "other": c.other}},
				[2]any{key, params}, c.modelKey)
		}
		key, params = fpMessageKey(t, model.UpdateFpAuditTarget(other.Id, map[string]any{"model_key": "case/model-r"}))
		assert.Equal(t, [2]any{model.ErrFpAuditTargetModelRecorded.Key, map[string]any{"model": "case/model-r", "other": "Case/Model-R"}},
			[2]any{key, params})
		require.NoError(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: "Case/Model-S"}))

		// Locking the status of the other key never returns the REJECT row:
		// MySQL's unique index cannot hold a second row, so the lock fails
		// there; elsewhere the key gets its own row.
		err = model.DB.Transaction(func(tx *gorm.DB) error {
			locked, err := model.LockFpModelStatus(tx, "case/model-s", model.FpPathE2E)
			if err == nil {
				assert.Equal(t, [2]string{"case/model-s", ""}, [2]string{locked.ModelKey, locked.State})
			}
			return err
		})
		if common.UsingMainDatabase(common.DatabaseTypeMySQL) {
			require.ErrorContains(t, err, `model key "case/model-s" is stored as "Case/Model-S"`)
		} else {
			require.NoError(t, err)
		}
	})
}

// TestAuditLayerModes checks the end-to-end layer modes of the method. Each
// layer starts in its non-hard mode; a method version may make L1 or L0
// hard, or LINEUP scored, only by citing an imported honest end-to-end
// evaluation of that layer that is logged at the cited index and found no
// false result in at least 50 runs.
func TestAuditLayerModes(t *testing.T) {
	useTestDatabase(t)
	s := operation_setting.GetFingerprintSetting()
	imported := `{"source":"e2e_evaluation","environment":"lab"}`
	rows := []model.FpEvalResult{
		{Scenario: "honest/l1", N: 50, LogIndex: 7, Detail: imported},
		{Scenario: "honest/l0", N: 60, LogIndex: 8, Detail: imported},
		{Scenario: "honest/lineup", N: 50, LogIndex: 9, Detail: imported},
		{Scenario: "honest/l1", N: 50, Detections: 1, LogIndex: 10, Detail: imported},
		{Scenario: "honest/l1", N: 49, LogIndex: 11, Detail: imported},
		{Scenario: "honest/l1", N: 50, LogIndex: model.FpLogIndexNone, Detail: imported},
		{Scenario: "honest/l1", N: 50, LogIndex: 12, Detail: `{"source":"calibration","environment":"simulation"}`},
		{Scenario: "honest", N: 200, LogIndex: 13, Detail: `{"scenario":"honest","runs":200}`},
	}
	require.NoError(t, model.InsertFpEvalResults(model.DB, rows))
	basis := func(i int) []string {
		return []string{fmt.Sprintf("eval:%d@%d", rows[i].Id, max(rows[i].LogIndex, 0))}
	}
	withModes := func(edit func(a *AuditSuite)) MethodDefinition {
		def := CurrentMethodDefinition(s)
		audit := *def.Suite.Audit
		edit(&audit)
		def.Suite.Audit = &audit
		def.Tests["audit_l1_mode"] = audit.L1.Evidence
		def.Tests["audit_lineup_mode"] = audit.Lineup.Evidence
		def.Tests["audit_l0_mode"] = audit.L0.Evidence
		return def
	}

	// The default modes need no basis.
	v1, err := ActivateMethod(CurrentMethodDefinition(s), 100)
	require.NoError(t, err)

	var message *common.Message
	for name, edit := range map[string]func(a *AuditSuite){
		"hard L1 without a basis":         func(a *AuditSuite) { a.L1.Evidence = AuditModeHard },
		"scored LINEUP without a basis":   func(a *AuditSuite) { a.Lineup.Evidence = AuditModeScored },
		"hard L1 with a hand-typed basis": func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, []string{"honest/l1"} },
	} {
		_, err := ActivateMethod(withModes(edit), 200)
		require.ErrorAs(t, err, &message, name)
		assert.Contains(t, message.Params["name"], ".evidence_basis", name)
	}
	notHonest, detected, unlogged := "not the honest evaluation of this layer", "must show no detection in at least 50 runs", "not logged at that index"
	for _, row := range []struct {
		name    string
		edit    func(a *AuditSuite)
		problem string
	}{
		{"no such evaluation result", func(a *AuditSuite) {
			a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, []string{fmt.Sprintf("eval:%d@7", rows[len(rows)-1].Id+1)}
		}, "no such evaluation result"},
		{"the honest result of another layer", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(1) }, notHonest},
		{"the overall honest result", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(7) }, notHonest},
		{"a detection", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(3) }, detected},
		{"fewer than 50 runs", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(4) }, detected},
		{"not logged", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(5) }, unlogged},
		{"logged at another index", func(a *AuditSuite) {
			a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, []string{fmt.Sprintf("eval:%d@%d", rows[0].Id, rows[0].LogIndex+1)}
		}, unlogged},
		{"a calibration result", func(a *AuditSuite) { a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(6) }, "not an imported end-to-end evaluation"},
		{"one bad entry of two", func(a *AuditSuite) {
			a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, append(basis(0), basis(3)...)
		}, detected},
		{"scored LINEUP on the L1 result", func(a *AuditSuite) { a.Lineup.Evidence, a.Lineup.EvidenceBasis = AuditModeScored, basis(0) }, notHonest},
		{"hard L0 on the LINEUP result", func(a *AuditSuite) { a.L0.Evidence, a.L0.EvidenceBasis = AuditModeHard, basis(2) }, notHonest},
	} {
		_, err := ActivateMethod(withModes(row.edit), 300)
		require.Error(t, err, row.name)
		assert.Contains(t, err.Error(), "evidence basis", row.name)
		assert.Contains(t, err.Error(), row.problem, row.name)
	}
	active, err := model.GetActiveFpMethodVersion()
	require.NoError(t, err)
	assert.Equal(t, v1.Id, active.Id, "a refused mode creates no version")

	// With a qualifying basis each layer switches, as a new version whose
	// definition shows the mode and the basis.
	hard := withModes(func(a *AuditSuite) {
		a.L1.Evidence, a.L1.EvidenceBasis = AuditModeHard, basis(0)
		a.L0.Evidence, a.L0.EvidenceBasis = AuditModeHard, basis(1)
		a.Lineup.Evidence, a.Lineup.EvidenceBasis = AuditModeScored, basis(2)
	})
	v2, err := ActivateMethod(hard, 400)
	require.NoError(t, err)
	assert.Equal(t, "v2", v2.Version)
	loaded, err := LoadMethodDefinition(v2)
	require.NoError(t, err)
	assert.Equal(t, [3]string{"hard", "scored", "hard"}, [3]string{loaded.Suite.Audit.L1.Evidence, loaded.Suite.Audit.Lineup.Evidence, loaded.Suite.Audit.L0.Evidence})
	assert.Equal(t, [3]string{"hard", "scored", "hard"}, [3]string{loaded.Tests["audit_l1_mode"], loaded.Tests["audit_lineup_mode"], loaded.Tests["audit_l0_mode"]})
	assert.Equal(t, []string{fmt.Sprintf("eval:%d@7", rows[0].Id)}, loaded.Suite.Audit.L1.EvidenceBasis)
	assert.Equal(t, []string{fmt.Sprintf("eval:%d@8", rows[1].Id)}, loaded.Suite.Audit.L0.EvidenceBasis)
	assert.Equal(t, []string{fmt.Sprintf("eval:%d@9", rows[2].Id)}, loaded.Suite.Audit.Lineup.EvidenceBasis)

	// Calibrate honours the L1 mode. The substitute's tokenizer differs from
	// the target's, but its KBF answers all match the reference, so only L1
	// tells it apart: under a hard L1 every substitution audit is a REJECT on
	// L1_mismatch, under the default flag_only L1 none is. A method without
	// an audit suite keeps L1 hard. The L1 rounds are simulated in every
	// mode, so the honest audits, which give no L1 evidence, draw exactly
	// the same KBF answers.
	small := *s
	small.HonestControlRuns, small.SubstitutionControlRuns = 40, 20
	rng := stats.NewSeededRand(11)
	pool := &KBFPool{ItemsPerRequest: 1, Honest: map[string][]KBFAnswer{}}
	substitute := SubstitutePool{ReferenceID: 2, ModelKey: "model-b", Family: "fam-b",
		L1: judge.L1Vector{"s1": 12, "s2": 20, "s3": 35, "s4": 41}, KBF: map[string][]KBFAnswer{}, FC: map[string][]string{}}
	var items []string
	for i := range 60 {
		id := fmt.Sprintf("item-%02d", i)
		items = append(items, id)
		for range 4 {
			pool.Honest[id] = append(pool.Honest[id], KBFAnswer{Valid: true, Match: rng.Float64() >= 0.05})
		}
		substitute.KBF[id] = []KBFAnswer{{Valid: true, Match: true}, {Valid: true, Match: true}}
	}
	pool.Batches, pool.KSelf, pool.NSelf = [][]string{items}, 3, 60
	flagOnly := CurrentMethodDefinition(&small)
	require.Equal(t, AuditModeFlagOnly, flagOnly.Suite.Audit.L1.Evidence)
	pool.P0 = judge.KBFP0(pool.KSelf, pool.NSelf, flagOnly.Thresholds)
	in := CalibrationInput{Scope: "l1-mode", ModelKey: "model-a", Family: "fam-a",
		L1: judge.L1Vector{"s1": 10, "s2": 20, "s3": 30, "s4": 40}, KBF: pool, Substitutes: []SubstitutePool{substitute}}
	hardL1 := CurrentMethodDefinition(&small)
	hardAudit := *hardL1.Suite.Audit
	hardAudit.L1.Evidence = AuditModeHard
	hardL1.Suite.Audit = &hardAudit
	noAudit := CurrentMethodDefinition(&small)
	noAudit.Suite.Audit = nil

	flagReport, err := Calibrate(in, flagOnly, Deps{Seed: 5})
	require.NoError(t, err)
	hardReport, err := Calibrate(in, hardL1, Deps{Seed: 5})
	require.NoError(t, err)
	noAuditReport, err := Calibrate(in, noAudit, Deps{Seed: 5})
	require.NoError(t, err)
	require.Len(t, flagReport.Substitution, 1)
	require.Len(t, hardReport.Substitution, 1)
	assert.Equal(t, [3]int{20, 20, 20}, [3]int{hardReport.Substitution[0].Rejections, hardReport.Substitution[0].HardEvidence, hardReport.Substitution[0].Results[judge.ResultReject]})
	assert.Equal(t, [3]int{0, 0, 0}, [3]int{flagReport.Substitution[0].Rejections, flagReport.Substitution[0].HardEvidence, flagReport.Substitution[0].Results[judge.ResultReject]})
	assert.Equal(t, map[string]float64{"model-b": 1}, hardReport.Distinguish)
	assert.Equal(t, map[string]float64{"model-b": 0}, flagReport.Distinguish)
	assert.Equal(t, hardReport.Substitution[0].Layers, flagReport.Substitution[0].Layers, "the KBF layer is unchanged")
	assert.Equal(t, hardReport.Honest, flagReport.Honest, "the honest audits draw the same answers in both modes")
	assert.Zero(t, flagReport.Honest.HardEvidence)
	assert.Equal(t, hardReport, noAuditReport, "a method without an audit suite keeps L1 hard")

	// The finalize of an audit honours the modes the run started with
	// (AuditRecord.Modes), whatever the current suite says: an L1 mismatch
	// is a flag under flag_only and hard evidence under hard; LINEUP enters
	// the decision only when scored; a failed or mismatched L0 signature is
	// a flag under flag_only and hard evidence under hard, and an
	// unavailable signature is a flag in both modes. A stopped run keeps its
	// judged layers but is INCONCLUSIVE with the stop as its reason.
	//
	// L1 is judged against the library of every active and stale baseline
	// and its discriminators (dr §7.1), one entry per model, official
	// measurements first: an answer that matches a sibling of the claimed
	// model's family is indistinguishable, not a hidden prompt, and one that
	// matches a model of another family names it as compatible.
	runtime := CurrentMethodDefinition(s)
	type modes struct{ l1, lineup, l0 string }
	defaults := modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeFlagOnly}
	ownVector, otherVector, siblingVector, thirdVector := judge.L1Vector{}, judge.L1Vector{}, judge.L1Vector{}, judge.L1Vector{}
	for i, str := range probe.L1Strings {
		ownVector[str.ID], otherVector[str.ID], siblingVector[str.ID], thirdVector[str.ID] = 10+i, 10+3*i, 12+i, 10+5*i
	}
	data := BaselineData{ModelKey: "model-a", Vendor: VendorOpenAI, L1: &BaselineL1{Method: "count_endpoint", Family: "fam-a", Vector: ownVector},
		Discriminators: []BaselineDiscriminator{{ReferenceID: 2, ModelKey: "model-b", SourceType: SourceTypeOfficial,
			L1: &BaselineL1{Method: "count_endpoint", Family: "fam-b", Vector: otherVector}}}}
	catalogued := func(modelKey, family string, vector judge.L1Vector) model.LongText {
		return model.LongText(testJSON(t, BaselineData{ModelKey: modelKey, Vendor: VendorOpenAI, L1: &BaselineL1{Method: "count_endpoint", Family: family, Vector: vector}}))
	}
	// The catalogue: the run's own baseline, a sibling of model-a's family,
	// a model of another family measured through a router, a router
	// measurement of model-b that the official discriminator measurement
	// outranks, and a baseline whose data does not read.
	library := auditL1Library(&model.FpBaseline{Id: 10, ModelKey: "model-a"}, data, []model.FpBaseline{
		{Id: 10, ModelKey: "model-a", SourceType: SourceTypeOfficial, Data: catalogued("model-a", "fam-a", ownVector)},
		{Id: 11, ModelKey: "model-c", SourceType: SourceTypeOfficial, Data: catalogued("model-c", "fam-a", siblingVector)},
		{Id: 12, ModelKey: "model-d", SourceType: SourceTypeOpenRouter, Data: catalogued("model-d", "fam-d", thirdVector)},
		{Id: 13, ModelKey: "model-b", SourceType: SourceTypeOpenRouter, Data: catalogued("model-b", "fam-b", siblingVector)},
		{Id: 14, ModelKey: "model-e", SourceType: SourceTypeOfficial, Data: "{"},
	})
	type layerCase struct {
		name    string
		suite   modes // the method's current modes
		started modes // the modes of the run's start
		l1      judge.L1Vector
		lineupU float64
		l0      probe.L0Verdict
		stop    string
		// expected
		result      string
		reason      string
		hard        []string
		validLayers int
		flags       map[string]string // flag -> detail
		l1Outcome   judge.L1Outcome
		compatible  []string
	}
	for _, c := range []layerCase{
		{name: "L1 matches a catalogued sibling", suite: defaults, started: defaults, l1: siblingVector,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{},
			l1Outcome: judge.L1Indistinguishable, compatible: []string{"model-a", "model-c"}},
		{name: "L1 matches a catalogued model of another family", suite: defaults, started: defaults, l1: thirdVector,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagL1Mismatch: "model-d"},
			l1Outcome: judge.L1Mismatch, compatible: []string{"model-d"}},
		{name: "L1 mismatch, flag_only", suite: defaults, started: defaults, l1: otherVector,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagL1Mismatch: "model-b"},
			l1Outcome: judge.L1Mismatch, compatible: []string{"model-b"}},
		{name: "L1 mismatch, hard", suite: modes{AuditModeHard, AuditModeAdvisory, AuditModeFlagOnly}, started: modes{AuditModeHard, AuditModeAdvisory, AuditModeFlagOnly}, l1: otherVector,
			result: judge.ResultReject, reason: "hard_evidence", hard: []string{judge.HardL1Mismatch}, flags: map[string]string{}},
		{name: "L1 mismatch, hard now but flag_only at the start", suite: modes{AuditModeHard, AuditModeAdvisory, AuditModeFlagOnly}, started: defaults, l1: otherVector,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagL1Mismatch: "model-b"}},
		{name: "L1 consistent, hard", suite: modes{AuditModeHard, AuditModeAdvisory, AuditModeFlagOnly}, started: modes{AuditModeHard, AuditModeAdvisory, AuditModeFlagOnly}, l1: ownVector,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{}},
		{name: "LINEUP advisory", suite: defaults, started: defaults, lineupU: 0.001,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{}},
		{name: "LINEUP scored", suite: modes{AuditModeFlagOnly, AuditModeScored, AuditModeFlagOnly}, started: modes{AuditModeFlagOnly, AuditModeScored, AuditModeFlagOnly}, lineupU: 0.001,
			result: judge.ResultReject, reason: "p_audit_below_alpha", hard: []string{}, validLayers: 1, flags: map[string]string{}},
		{name: "LINEUP scored, honest turns", suite: modes{AuditModeFlagOnly, AuditModeScored, AuditModeFlagOnly}, started: modes{AuditModeFlagOnly, AuditModeScored, AuditModeFlagOnly}, lineupU: 0.6,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, validLayers: 1, flags: map[string]string{}},
		{name: "L0 failed, flag_only", suite: defaults, started: defaults, l0: probe.L0Failed,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagL0Failed: "synthetic reason"}},
		{name: "L0 mismatch, flag_only", suite: defaults, started: defaults, l0: probe.L0Mismatch,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagL0Mismatch: "synthetic reason"}},
		{name: "L0 failed, hard", suite: modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeHard}, started: modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeHard}, l0: probe.L0Failed,
			result: judge.ResultReject, reason: "hard_evidence", hard: []string{judge.HardL0Failed}, flags: map[string]string{}},
		{name: "L0 unavailable, flag_only", suite: defaults, started: defaults, l0: probe.L0Unavailable,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagSignatureUnavailable: string(probe.L0Unavailable)}},
		{name: "L0 signature dropped, hard", suite: modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeHard}, started: modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeHard}, l0: probe.L0SignatureDropped,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{FlagSignatureUnavailable: string(probe.L0SignatureDropped)}},
		{name: "L0 request modified, hard", suite: modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeHard}, started: modes{AuditModeFlagOnly, AuditModeAdvisory, AuditModeHard}, l0: probe.L0RequestModified,
			result: judge.ResultInconclusive, reason: "too_few_valid_layers", hard: []string{}, flags: map[string]string{}},
		{name: "a stopped run with hard evidence", suite: modes{AuditModeHard, AuditModeAdvisory, AuditModeHard}, started: modes{AuditModeHard, AuditModeAdvisory, AuditModeHard}, l1: otherVector, l0: probe.L0Failed,
			stop: AuditStopAccountUnauthorized, result: judge.ResultInconclusive, reason: AuditStopAccountUnauthorized, hard: []string{}, flags: map[string]string{}},
	} {
		suite := *runtime.Suite.Audit
		suite.L1.Evidence, suite.Lineup.Evidence, suite.L0.Evidence = c.suite.l1, c.suite.lineup, c.suite.l0
		in := finalizeInput{run: &model.FpRun{Id: 1, Kind: model.FpRunKindE2E}, def: runtime, suite: suite, data: data, seed: 3, stop: c.stop,
			record: AuditRecord{Modes: AuditModes{L1: c.started.l1, Lineup: c.started.lineup, L0: c.started.l0}}, l1Library: library}
		seq := 0
		add := func(layer, probeID string, round, sample int, result *model.FpProbeResult) {
			seq++
			row := model.FpRunRequest{Seq: seq, Layer: layer, ProbeId: probeID, Round: round, SampleIdx: sample, Attempts: 1,
				SentAt: 1, Status: model.FpRunRequestStatusAnswered}
			if result != nil {
				result.Id, result.Layer, result.ProbeId, result.Source = int64(seq), layer, probeID, sourceAudited
				row.ResultId = result.Id
				in.results = append(in.results, *result)
			}
			in.requests = append(in.requests, row)
		}
		if c.l1 != nil {
			for round := 1; round <= 3; round++ {
				for i, str := range probe.L1Strings {
					add(LayerL1, str.ID, round, i, &model.FpProbeResult{Valid: true, InputTokens: c.l1[str.ID]})
				}
			}
		}
		if c.lineupU > 0 {
			in.record.Lineup = &AuditLineup{Evidence: c.started.lineup, Turns: []AuditLineupTurn{}}
			for i := range runtime.Suite.Lineup.Turns {
				add(LayerLineup, fmt.Sprintf("s%d#%d", i, i), 0, i, &model.FpProbeResult{Valid: true})
				in.record.Lineup.Turns = append(in.record.Lineup.Turns, AuditLineupTurn{Seq: seq, Valid: true, U: c.lineupU})
			}
		}
		if c.l0 != "" {
			add(LayerL0, "check", 0, 0, &model.FpProbeResult{Valid: true})
			in.record.L0 = &AuditL0{Verdict: string(c.l0), Reason: "synthetic reason", Mode: c.started.l0}
		}

		out := judgeAudit(in)
		assert.Equal(t, [3]any{c.result, c.reason, c.hard}, [3]any{out.decision.Result, out.decision.Reason, out.decision.HardEvidence}, c.name)
		assert.Equal(t, c.validLayers, out.decision.ValidLayers, c.name)
		assert.Equal(t, out.decision, out.record.Decision, c.name)
		assert.Equal(t, c.stop, out.record.Stop, c.name)
		flags := map[string]string{}
		for _, f := range out.flags {
			flags[f.Name] = f.Detail
		}
		assert.Equal(t, c.flags, flags, c.name)
		if c.l1 != nil {
			assert.Equal(t, c.started.l1, out.record.L1.Mode, c.name)
		}
		if c.l1Outcome != "" {
			assert.Equal(t, [2]any{c.l1Outcome, c.compatible}, [2]any{out.record.L1.Result.Outcome, out.record.L1.Result.Compatible}, c.name)
		}
		if c.lineupU > 0 {
			assert.Equal(t, [2]any{c.started.lineup, runtime.Suite.Lineup.Turns}, [2]any{out.record.Lineup.Evidence, out.record.Lineup.Result.K}, c.name)
		}
	}
}

// ---------------------------------------------------------------------------
// Transparency log
// ---------------------------------------------------------------------------

// logTestOrigin names the test logs, and logTestNow is where their clock
// starts.
const (
	logTestOrigin = "log.example.test/fingerprint-log"
	logTestNow    = int64(1_800_000_000)
)

// logTestKey is a log signing key derived from a fixed test-only seed.
type logTestKey struct {
	skey, vkey string
}

func newLogTestKey(t *testing.T, seed byte, origin string) logTestKey {
	t.Helper()
	skey, vkey, err := note.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{seed}, 32)), origin)
	require.NoError(t, err)
	return logTestKey{skey: skey, vkey: vkey}
}

// newAnchorTestKey is a PKCS#8 PEM ECDSA P-256 key whose scalar is the
// test-only byte seed, 32 times.
func newAnchorTestKey(t *testing.T, seed byte) string {
	t.Helper()
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), bytes.Repeat([]byte{seed}, 32))
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// logTestFixture is the environment of a transparency log test: audits
// enabled, test-only log and anchor keys in the environment, a clock the
// test sets, and a recorder of the log's root notices.
type logTestFixture struct {
	key     logTestKey
	anchor  string
	now     atomic.Int64
	mu      sync.Mutex
	notices []string // kind/subject/params
}

// useTestLog installs a logTestFixture over the current dependencies, all
// restored after the test. The test creates the log with InitLog.
func useTestLog(t *testing.T) *logTestFixture {
	t.Helper()
	f := &logTestFixture{key: newLogTestKey(t, 1, logTestOrigin), anchor: newAnchorTestKey(t, 0x11)}
	f.now.Store(logTestNow)
	setFingerprintOptions(t, map[string]string{"enabled": "true"})
	for _, name := range []string{EnvLogSigningKeyFile, EnvLogPreviousSigningKey, EnvLogPreviousSigningKeyFile, EnvAnchorKeyFile} {
		t.Setenv(name, "")
	}
	t.Setenv(EnvLogSigningKey, f.key.skey)
	t.Setenv(EnvAnchorKey, f.anchor)
	previousDeps, previousNotice := configuredDeps.Load(), logRootNotice
	var d Deps
	if previousDeps != nil {
		d = *previousDeps
	}
	d.Now = func() time.Time { return time.Unix(f.now.Load(), 0) }
	d.NotifyRoot = nil
	Configure(d)
	logRootNotice = func(kind, subject string, params map[string]any) (bool, error) {
		// Deps.NotifyRoot is nil, so NotifyRoot only checks the kind, the
		// subject and the params against the notice table.
		_, err := NotifyRoot(kind, subject, params)
		f.mu.Lock()
		defer f.mu.Unlock()
		if err != nil {
			f.notices = append(f.notices, "invalid: "+err.Error())
			return false, err
		}
		f.notices = append(f.notices, fmt.Sprintf("%s/%s/%v", kind, subject, params))
		return true, nil
	}
	t.Cleanup(func() {
		configuredDeps.Store(previousDeps)
		logRootNotice = previousNotice
	})
	return f
}

// takeNotices returns the notices recorded since the last call.
func (f *logTestFixture) takeNotices() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	notices := f.notices
	f.notices = nil
	return notices
}

// setFingerprintOptions loads fingerprint options (names without the
// prefix) as the option loader does; every fingerprint option is restored
// after the test.
func setFingerprintOptions(t *testing.T, values map[string]string) {
	t.Helper()
	prefix := operation_setting.FingerprintOptionKeyPrefix
	saved := map[string]string{}
	for key, value := range config.GlobalConfig.ExportAllConfigs() {
		if strings.HasPrefix(key, prefix) {
			saved[key] = value
		}
	}
	t.Cleanup(func() { require.NoError(t, config.GlobalConfig.LoadFromDB(saved)) })
	update := map[string]string{}
	for key, value := range values {
		update[prefix+key] = value
	}
	require.NoError(t, config.GlobalConfig.LoadFromDB(update))
}

// serverLogCapture collects the server log lines (SysLog and SysError)
// written during a test.
type serverLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *serverLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *serverLogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func captureServerLog(t *testing.T) *serverLogCapture {
	t.Helper()
	c := &serverLogCapture{}
	common.LogWriterMu.Lock()
	previous, previousError := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = c, c
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter, gin.DefaultErrorWriter = previous, previousError
		common.LogWriterMu.Unlock()
	})
	return c
}

// requireLogConsistent checks the invariants of the stored log and returns
// its entries: they sit at indexes 0..n-1 with their leaf hashes, and the
// committed root equals both MerkleRoot of the canonical entries and the
// tree hash of fp_log_hashes.
func requireLogConsistent(t *testing.T) []model.FpLogEntry {
	t.Helper()
	entries, err := model.ListFpLogEntries(model.FpLogEntryFilter{}, 0, 0)
	require.NoError(t, err)
	leaves := make([][]byte, len(entries))
	for i, e := range entries {
		require.Equal(t, int64(i), e.LogIndex)
		leaves[i] = []byte(e.CanonicalJSON)
		leaf := LeafHash(leaves[i])
		require.Equal(t, hex.EncodeToString(leaf[:]), e.LeafHash, "entry %d", i)
	}
	size, root, err := LogTreeHead()
	require.NoError(t, err)
	require.Equal(t, int64(len(entries)), size)
	require.Equal(t, MerkleRoot(leaves), root)
	stored, err := tlog.TreeHash(size, LogHashReader(model.DB))
	require.NoError(t, err)
	require.Equal(t, root, stored)
	return entries
}

// logEntryBody decodes the body of a stored log entry.
func logEntryBody[T any](t *testing.T, e model.FpLogEntry) T {
	t.Helper()
	var envelope struct {
		Schema string `json:"schema"`
		Body   T      `json:"body"`
	}
	require.NoError(t, common.UnmarshalJsonStr(string(e.CanonicalJSON), &envelope))
	require.Equal(t, LogEntrySchemaV1, envelope.Schema)
	return envelope.Body
}

// appendTestAnnotation appends an annotation of entry 0 with text.
func appendTestAnnotation(t *testing.T, text string) AppendedEntry {
	t.Helper()
	entry, appended, err := AppendForSubject(context.Background(), nil, func(*gorm.DB) (LogAppend, error) {
		return LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: text}, Subject: "entry:0"}, nil
	}, nil)
	require.NoError(t, err)
	require.True(t, appended)
	return entry
}

// TestTransparencyLogAppend checks the append path on every database: the
// stored tree equals MerkleRoot of the canonical entries and every
// inclusion and consistency proof checks out; entry times never go back;
// malformed appends are refused; 8 concurrent appenders get exactly the
// next 200 indexes; a unique subject is appended once; a lost
// compare-and-set fails the transaction and is retried; and an append in a
// transaction that read the log before another append committed lands
// after it.
func TestTransparencyLogAppend(t *testing.T) {
	useTestDatabase(t)
	f := useTestLog(t)
	ctx := context.Background()

	// Nothing is appended or proved before genesis.
	_, _, err := AppendForSubject(ctx, nil, func(*gorm.DB) (LogAppend, error) {
		return LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{}, Subject: "entry:0"}, nil
	}, nil)
	require.ErrorIs(t, err, ErrLogNotInitialized)
	_, err = ProveInclusion(0, 1)
	require.ErrorIs(t, err, ErrLogNotInitialized)
	initialized, err := LogInitialized()
	require.NoError(t, err)
	assert.False(t, initialized)

	_, err = InitLog(ctx)
	require.NoError(t, err)
	initialized, err = LogInitialized()
	require.NoError(t, err)
	assert.True(t, initialized)

	// Entry times never go back, even when the clock does.
	var times []int64
	for i, now := range []int64{logTestNow + 10, logTestNow + 5, logTestNow + 20, logTestNow + 20, logTestNow + 30, logTestNow + 31} {
		f.now.Store(now)
		entry := appendTestAnnotation(t, fmt.Sprintf("note %d", i))
		assert.Equal(t, [2]int64{int64(i + 1), int64(i + 2)}, [2]int64{entry.Index, entry.TreeSize})
		times = append(times, entry.Time)
	}
	assert.Equal(t, []int64{logTestNow + 10, logTestNow + 10, logTestNow + 20, logTestNow + 20, logTestNow + 30, logTestNow + 31}, times)
	f.now.Store(logTestNow)

	entries := requireLogConsistent(t)
	n := int64(len(entries))
	leaves := make([][]byte, n)
	for i, e := range entries {
		leaves[i] = []byte(e.CanonicalJSON)
	}
	for size := int64(1); size <= n; size++ {
		root := MerkleRoot(leaves[:size])
		for index := range size {
			proof, err := ProveInclusion(index, size)
			require.NoError(t, err)
			require.NoError(t, tlog.CheckRecord(proof, size, root, index, LeafHash(leaves[index])), "entry %d in tree %d", index, size)
		}
		for old := int64(1); old <= size; old++ {
			proof, err := ProveConsistency(old, size)
			require.NoError(t, err)
			require.NoError(t, tlog.CheckTree(proof, size, root, old, MerkleRoot(leaves[:old])), "tree %d in tree %d", old, size)
		}
	}
	// The read functions serve the stored bytes and the same proofs.
	inclusion, err := GetInclusionProof(2, n)
	require.NoError(t, err)
	proof, err := ProveInclusion(2, n)
	require.NoError(t, err)
	assert.Equal(t, entries[2].LeafHash, inclusion.LeafHash)
	require.Len(t, inclusion.Hashes, len(proof))
	for i, h := range proof {
		assert.Equal(t, hex.EncodeToString(h[:]), inclusion.Hashes[i])
	}
	page, err := ListLogEntries(LogEntriesQuery{From: 1})
	require.NoError(t, err)
	assert.Equal(t, [2]int64{n, -1}, [2]int64{page.TreeSize, page.NextFrom})
	require.Len(t, page.Entries, int(n-1))
	assert.Equal(t, string(entries[1].CanonicalJSON), page.Entries[0].CanonicalJSON)
	last, err := GetLogEntry(n - 1)
	require.NoError(t, err)
	assert.Equal(t, LogEntryView{Index: n - 1, Type: string(LogEntryAnnotation), LeafHash: entries[n-1].LeafHash,
		CanonicalJSON: string(entries[n-1].CanonicalJSON), CreatedAt: logTestNow + 31}, last)
	for _, c := range []struct {
		name string
		call func() error
		key  string
	}{
		{"index at the tree size", func() error { _, err := ProveInclusion(n, n); return err }, "Log index {{index}} is out of range"},
		{"negative index", func() error { _, err := ProveInclusion(-1, n); return err }, "Log index {{index}} is out of range"},
		{"tree beyond the log", func() error { _, err := ProveInclusion(0, n+1); return err }, "Tree size {{size}} is out of range"},
		{"empty old tree", func() error { _, err := ProveConsistency(0, n); return err }, "Tree size {{size}} is out of range"},
		{"old tree larger", func() error { _, err := ProveConsistency(n, n-1); return err }, "Tree size {{size}} is out of range"},
		{"entry beyond the log", func() error { _, err := GetLogEntry(n); return err }, "Log index {{index}} is out of range"},
		{"page beyond the log", func() error { _, err := ListLogEntries(LogEntriesQuery{To: n + 1}); return err }, "Log index {{index}} is out of range"},
	} {
		key, _ := fpMessageKey(t, c.call())
		assert.Equal(t, c.key, key, c.name)
	}

	// Malformed appends are refused before anything is written.
	long := strings.Repeat("x", logIndexColumnMaxBytes+1)
	for name, a := range map[string]LogAppend{
		"reserved type":           {Type: LogEntryExternalSubmission, Body: ExternalSubmissionBody{}, Subject: "x"},
		"reserved sentinel type":  {Type: LogEntrySentinelReveal, Body: AnnotationBody{}, Subject: "x"},
		"unknown type":            {Type: "bogus", Body: AnnotationBody{}, Subject: "x"},
		"no body":                 {Type: LogEntryAnnotation, Subject: "x"},
		"nil body":                {Type: LogEntryAnnotation, Body: (*AnnotationBody)(nil), Subject: "x"},
		"no subject":              {Type: LogEntryAnnotation, Body: AnnotationBody{}},
		"subject over 128 bytes":  {Type: LogEntryAnnotation, Body: AnnotationBody{}, Subject: long},
		"model key over 128":      {Type: LogEntryAnnotation, Body: AnnotationBody{}, Subject: "x", ModelKey: long},
		"NUL in the subject":      {Type: LogEntryAnnotation, Body: AnnotationBody{}, Subject: "a\x00b"},
		"model key not UTF-8":     {Type: LogEntryAnnotation, Body: AnnotationBody{}, Subject: "x", ModelKey: "\xff"},
		"body that is not finite": {Type: LogEntryEval, Body: EvalBody{CILo: math.Inf(1)}, Subject: "x"},
	} {
		err := model.DB.Transaction(func(tx *gorm.DB) error {
			_, err := AppendLogEntryTx(tx, a)
			return err
		})
		assert.Error(t, err, name)
	}
	size, _, err := LogTreeHead()
	require.NoError(t, err)
	require.Equal(t, n, size, "a refused append writes nothing")

	// 8 concurrent appenders × 25 appends get exactly the next 200 indexes.
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		indexes = map[int64]int{}
		failed  []error
	)
	for w := range 8 {
		wg.Go(func() {
			for i := range 25 {
				entry, _, err := AppendForSubject(ctx, nil, func(*gorm.DB) (LogAppend, error) {
					return LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: fmt.Sprintf("w%d-%d", w, i)}, ModelKey: "model-a", Subject: "entry:0"}, nil
				}, nil)
				mu.Lock()
				if err != nil {
					failed = append(failed, err)
				} else {
					indexes[entry.Index]++
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	require.Empty(t, failed)
	want := map[int64]int{}
	for i := range int64(200) {
		want[n+i] = 1
	}
	assert.Equal(t, want, indexes)
	requireLogConsistent(t)

	// One unique subject: exactly one of 8 concurrent appends lands.
	var landed, refused atomic.Int32
	failed = nil
	for range 8 {
		wg.Go(func() {
			_, _, err := AppendForSubject(ctx, nil, func(*gorm.DB) (LogAppend, error) {
				return LogAppend{Type: LogEntryAnchor, Body: AnchorBody{CheckpointSize: 1, OTS: []OTSAnchorRef{}}, Subject: "checkpoint:1", UniqueSubject: true}, nil
			}, nil)
			switch {
			case err == nil:
				landed.Add(1)
			case errors.Is(err, ErrLogSubjectExists):
				refused.Add(1)
			default:
				mu.Lock()
				failed = append(failed, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	require.Empty(t, failed)
	assert.Equal(t, [2]int32{1, 7}, [2]int32{landed.Load(), refused.Load()})
	unique, err := model.ListFpLogEntries(model.FpLogEntryFilter{Subject: "checkpoint:1"}, 0, 0)
	require.NoError(t, err)
	assert.Len(t, unique, 1)

	// A compare-and-set that finds the tree moved underneath fails the
	// transaction with ErrFpLogConflict, which rolls the move back too; the
	// whole transaction is retried.
	moveTree := moveLogTreeOnNextAppend(t)
	before, _, err := LogTreeHead()
	require.NoError(t, err)
	moveTree.Store(true)
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		_, err := AppendLogEntryTx(tx, LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: "lost"}, Subject: "entry:0"})
		return err
	})
	require.ErrorIs(t, err, model.ErrFpLogConflict)
	assert.True(t, model.IsFpLogRetryable(err))
	size, _, err = LogTreeHead()
	require.NoError(t, err)
	assert.Equal(t, before, size)
	moveTree.Store(true)
	attempts := 0
	entry, appended, err := AppendForSubject(ctx, nil, func(*gorm.DB) (LogAppend, error) {
		attempts++
		return LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: "retried"}, Subject: "entry:0"}, nil
	}, nil)
	require.NoError(t, err)
	assert.True(t, appended)
	assert.Equal(t, [2]int64{2, before}, [2]int64{int64(attempts), entry.Index})

	// An append in a transaction that read the log first sees the appends
	// committed since (MySQL repeatable read). SQLite has one connection, so
	// nothing can commit in between there.
	serverDB := !common.UsingMainDatabase(common.DatabaseTypeSQLite)
	var read, other, own int64
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		state, err := model.GetFpLogState(tx)
		if err != nil {
			return err
		}
		read = state.TreeSize
		if _, err := model.ReadFpLogHashes(tx, []int64{0, 1, 2}, false); err != nil {
			return err
		}
		if serverDB {
			e, _, err := AppendForSubject(ctx, nil, func(*gorm.DB) (LogAppend, error) {
				return LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: "meanwhile"}, Subject: "entry:0"}, nil
			}, nil)
			if err != nil {
				return err
			}
			other = e.Index
		}
		e, err := AppendLogEntryTx(tx, LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: "after a read"}, Subject: "entry:0"})
		own = e.Index
		return err
	})
	require.NoError(t, err)
	if serverDB {
		assert.Equal(t, [2]int64{read, read + 1}, [2]int64{other, own})
	} else {
		assert.Equal(t, read, own)
	}
	requireLogConsistent(t)
}

// moveLogTreeOnNextAppend makes the next log append after the returned flag
// is set lose its compare-and-set, as if another appender had moved the
// tree first: the update of fp_log_state moves the tree inside the same
// transaction, so the rollback undoes it. The flag clears when used.
func moveLogTreeOnNextAppend(t *testing.T) *atomic.Bool {
	t.Helper()
	moveTree := &atomic.Bool{}
	const callback = "fp_test_move_log_tree"
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(callback, func(db *gorm.DB) {
		if db.Statement.Table != "fp_log_state" || !moveTree.CompareAndSwap(true, false) {
			return
		}
		_ = db.AddError(db.Session(&gorm.Session{NewDB: true}).Model(&model.FpLogState{}).Where("id = ?", model.FpLogStateID).
			UpdateColumn("tree_size", gorm.Expr("tree_size + ?", 1000)).Error)
	}))
	t.Cleanup(func() { _ = model.DB.Callback().Update().Remove(callback) })
	return moveTree
}

// testBaselineData is the data of an official OpenAI baseline of modelKey
// as a JSON object, for the caller to extend.
func testBaselineData(t *testing.T, modelKey string) map[string]any {
	t.Helper()
	text, err := common.Marshal(BaselineData{
		ModelKey: modelKey, SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, Protocol: ProtocolOpenAIChat,
		Profile: DefaultReferenceProfile(VendorOpenAI, SourceTypeOfficial, false),
		L1:      &BaselineL1{Method: "count_endpoint", Family: VendorOpenAI, Vector: judge.L1Vector{"tok_a": 5, "tok_b": 9}},
		KBF:     &BaselineKBF{BatchIDs: []string{"kbf-1"}, Items: 60, ItemsPerRequest: 1, KSelf: 1, NSelf: 60, P0: 0.08, R0: 0.03},
		FC:      &BaselineFC{BatchIDs: []string{"fc-1"}, Questions: 16, Counts: map[string][]int{"q1": {3, 1}}},
	})
	require.NoError(t, err)
	data := map[string]any{}
	require.NoError(t, common.Unmarshal(text, &data))
	return data
}

// testJSON is the JSON text of v.
func testJSON(t *testing.T, v any) string {
	t.Helper()
	text, err := common.Marshal(v)
	require.NoError(t, err)
	return string(text)
}

// TestLogEntryBuilders checks what each entry says: the canonical bytes of
// every type, the refusal of non-finite and oversized entries, the method
// entry (registration planning activates nothing; the run activates and
// logs the version), the audit entry of a run (its refusals, a stopped run,
// the filled fields and roles, the channel label), the baseline revision a
// run cites, and the order-independent digest of its probe results.
func TestLogEntryBuilders(t *testing.T) {
	f := newRegistrationFixture(t)
	lf := useTestLog(t)
	ctx := context.Background()
	discs := []*model.FpReference{f.disc}

	// Planning activates nothing: with no active version the plan names the
	// version the run will activate, and the run activates and logs it.
	require.NoError(t, model.DB.Where("1 = 1").Delete(&model.FpMethodVersion{}).Error)
	_, err := InitLog(ctx)
	require.NoError(t, err)
	plan, err := PlanRegistration(f.target, discs, f.options, &f.settings)
	require.NoError(t, err)
	assert.Equal(t, "v1", plan.MethodVersion)
	versions, err := model.ListFpMethodVersions()
	require.NoError(t, err)
	assert.Empty(t, versions, "planning activates no method version")
	_, err = NewRegistrationRun(f.target, plan)
	require.NoError(t, err)
	v1, err := model.GetActiveFpMethodVersion()
	require.NoError(t, err)
	require.Equal(t, "v1", v1.Version)
	assert.Equal(t, int64(1), v1.LogIndex)
	entries := requireLogConsistent(t)
	require.Len(t, entries, 2)
	assert.Equal(t, [2]string{string(LogEntryMethod), "method:v1"}, [2]string{entries[1].Type, entries[1].Subject})
	method := logEntryBody[MethodBody](t, entries[1])
	sum := sha256.Sum256(method.Definition)
	assert.Equal(t, MethodBody{Version: "v1", SuiteHash: hex.EncodeToString(sum[:]), Definition: []byte(v1.Definition), ActivatedAt: logTestNow}, method)
	assert.Equal(t, v1.SuiteHash, method.SuiteHash)

	// A plan made under another version is refused; the new version's entry
	// names the version it supersedes.
	s := operation_setting.GetFingerprintSetting()
	changed := *s
	changed.KBFBatchSize++
	v2, err := ActivateMethod(CurrentMethodDefinition(&changed), logTestNow)
	require.NoError(t, err)
	_, err = NewRegistrationRun(f.target, plan)
	key, _ := fpMessageKey(t, err)
	assert.Equal(t, "The estimate has changed, please review it again", key)
	entries = requireLogConsistent(t)
	require.Len(t, entries, 3)
	assert.Equal(t, v2.LogIndex, entries[2].LogIndex)
	assert.Equal(t, "v1", logEntryBody[MethodBody](t, entries[2]).SupersedesVersion)

	// Every type's canonical bytes, as appended.
	cases := []struct {
		typ  LogEntryType
		body any
		want string
	}{
		{LogEntryKeys, LogKeysBody{Origin: logTestOrigin, LogVerifierKeys: []string{logTestOrigin + "+01234567+AQID"},
			AnchorKeys: []AnchorKey{{Algorithm: AnchorKeyAlgorithm, PublicKeyDER: "MFkw", KeyID: "ab12"}}, Change: LogKeysGenesis,
			LabelScheme: LogLabelScheme, LabelKeyCommitment: "cd34", Rekor: &RekorTarget{URL: "https://rekor.example.test", LogID: "ef56"},
			OTSCalendars: []string{"https://ots.example.test"}},
			`{"body":{"anchor_keys":[{"algorithm":"ecdsa-p256-sha256","key_id":"ab12","public_key_der":"MFkw"}],"change":"genesis","label_key_commitment":"cd34","label_scheme":"hmac-sha256/v1:fp-channel-label/v1:8hex","log_verifier_keys":["log.example.test/fingerprint-log+01234567+AQID"],"origin":"log.example.test/fingerprint-log","ots_calendars":["https://ots.example.test"],"rekor":{"log_id":"ef56","url":"https://rekor.example.test"}},"schema":"fp-log/v1","time":1800000000,"type":"keys"}`},
		{LogEntryKeys, LogKeysBody{Origin: logTestOrigin, LogVerifierKeys: []string{"a", "b"}, AnchorKeys: []AnchorKey{},
			Change: LogKeysAddLogKey, Reason: LogKeyReasonScheduled},
			`{"body":{"anchor_keys":[],"change":"add_log_key","log_verifier_keys":["a","b"],"origin":"log.example.test/fingerprint-log","reason":"scheduled"},"schema":"fp-log/v1","time":1800000000,"type":"keys"}`},
		{LogEntryMethod, MethodBody{Version: "v2", SuiteHash: "aa", Definition: []byte(`{"version":"v2"}`), ActivatedAt: logTestNow, SupersedesVersion: "v1"},
			`{"body":{"activated_at":1800000000,"definition":{"version":"v2"},"suite_hash":"aa","supersedes_version":"v1","version":"v2"},"schema":"fp-log/v1","time":1800000000,"type":"method"}`},
		{LogEntryBaseline, BaselineBody{BaselineID: 7, Model: "model-a", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI,
			Protocol: string(ProtocolOpenAIChat), MethodVersion: "v2", MethodLogIndex: 1, CapturedAt: logTestNow, Profile: []byte(`{"audit":{}}`),
			DataSHA256: "bb", L1: map[string]int{"tok_b": 9, "tok_a": 5},
			KBF:                &BaselineKBFPublic{P0: 0.05, KSelf: 1, NSelf: 60, R0: 0.02, ItemsPerRequest: 1, BatchSize: 60},
			FC:                 &BaselineFCPublic{Questions: 16, Batches: []string{"fc-1"}, EmptyRule: "invalid"},
			Calibration:        CalibrationPublic{HonestRuns: 200, HonestFPR: 0.005, HonestFPRUpper95: 0.0236, PassRate: 0.9, Activatable: true, Distinguish: map[string]float64{"model-b": 1}},
			SupersedesLogIndex: -1, Revision: "fc_empty_invalid_v1"},
			`{"body":{"baseline_id":7,"calibration":{"activatable":true,"distinguish":{"model-b":1},"honest_fpr":0.005,"honest_fpr_upper95":0.0236,"honest_runs":200,"pass_rate":0.9},"captured_at":1800000000,"data_sha256":"bb","fc":{"batches":["fc-1"],"empty_rule":"invalid","questions":16},"kbf":{"batch_size":60,"items_per_request":1,"k_self":1,"n_self":60,"p0":0.05,"r0":0.02},"l1":{"tok_a":5,"tok_b":9},"method_log_index":1,"method_version":"v2","model":"model-a","profile":{"audit":{}},"protocol":"openai_chat","revision":"fc_empty_invalid_v1","source_type":"official","supersedes_log_index":-1,"vendor":"openai"},"schema":"fp-log/v1","time":1800000000,"type":"baseline"}`},
		{LogEntryBatchCommit, BatchCommitBody{BatchID: "kbf-1", Layer: LayerKBF, Model: "model-a", BaselineID: 7, BaselineLogIndex: 2,
			MethodVersion: "v2", ItemCount: 60, MerkleRoot: "cc", Leaf: "jcs item", Tree: "rfc6962", MaxUses: 20, MaxDays: 30, RevealDelayDays: 7},
			`{"body":{"baseline_id":7,"baseline_log_index":2,"batch_id":"kbf-1","item_count":60,"layer":"kbf","leaf":"jcs item","max_days":30,"max_uses":20,"merkle_root":"cc","method_version":"v2","model":"model-a","reveal_delay_days":7,"tree":"rfc6962"},"schema":"fp-log/v1","time":1800000000,"type":"batch_commit"}`},
		{LogEntryBatchReveal, BatchRevealBody{BatchID: "fc-1", CommitLogIndex: 3, MerkleRoot: "cc", ActivatedAt: logTestNow, RetiredAt: logTestNow + 86400,
			Uses: 20, Content: []byte(`{"items":[]}`), Reference: []byte(`{"q1":[3,1]}`)},
			`{"body":{"activated_at":1800000000,"batch_id":"fc-1","commit_log_index":3,"content":{"items":[]},"merkle_root":"cc","reference":{"q1":[3,1]},"retired_at":1800086400,"uses":20},"schema":"fp-log/v1","time":1800000000,"type":"batch_reveal"}`},
		{LogEntryAudit, AuditBody{RunID: 9, Kind: model.FpRunKindChannel, Path: model.FpPathChannel, TriggerKind: "admin", Model: "model-a",
			RunnerID: "local", NetworkPolicy: model.FpNetworkPolicyPublic, ChannelLabel: "1a2b3c4d", MethodVersion: "v2", MethodLogIndex: 1,
			BaselineLogIndex: 2, BaselineSource: SourceTypeOfficial, Batches: []AuditBatchRef{{BatchID: "kbf-1", Layer: LayerKBF, CommitLogIndex: 3}},
			ConfirmOfLogIndex: -1, Seed: "00000000000000ff", PlanHash: "dd", WindowStart: logTestNow, WindowEnd: logTestNow + 3600,
			StartedAt: logTestNow + 60, FinishedAt: logTestNow + 3000, ProbesSent: 40, Result: judge.ResultReject, DecisionReason: "p_audit_below_alpha",
			PAudit: new(0.0004), Layers: []AuditLayer{
				{Layer: LayerKBF, Role: AuditModeScored, P: new(0.0002), Valid: true, N: 30, Detail: []byte(`{"n":30}`)},
				{Layer: LayerL1, Role: AuditModeFlagOnly, Valid: true, N: 4, Detail: []byte(`{"outcome":"consistent"}`)}},
			HardEvidence: []string{}, PurityFlags: []PurityFlag{{Flag: "cache_absent"}, {Flag: "usage_missing", Value: 0.6}},
			Mix: &MixPublic{EpsMin: new(0.1), EpsMax: new(0.5), Lo: 0.05, Hi: 0.6}, Attribution: new("model-b"),
			Results: ResultsDigest{Count: 2, Root: "ee", Scheme: ResultsDigestSchemeV1}},
			`{"body":{"attribution":"model-b","baseline_log_index":2,"baseline_source":"official","batches":[{"batch_id":"kbf-1","commit_log_index":3,"layer":"kbf"}],"channel_label":"1a2b3c4d","confirm_of_log_index":-1,"decision_reason":"p_audit_below_alpha","finished_at":1800003000,"hard_evidence":[],"kind":"channel","layers":[{"detail":{"n":30},"layer":"kbf","n":30,"p":0.0002,"role":"scored","valid":true},{"detail":{"outcome":"consistent"},"layer":"l1","n":4,"p":null,"role":"flag_only","valid":true}],"method_log_index":1,"method_version":"v2","mix":{"eps_max":0.5,"eps_min":0.1,"hi":0.6,"lo":0.05},"model":"model-a","network_policy":"public","p_audit":0.0004,"path":"channel","plan_hash":"dd","probes_sent":40,"purity_flags":[{"flag":"cache_absent","value":null},{"flag":"usage_missing","value":0.6}],"result":"REJECT","results":{"count":2,"root":"ee","scheme":"fp-probe-result/v1: jcs leaves sorted by (layer, source, round, request_idx, sample_idx, probe_id, leaf bytes); rfc6962"},"run_id":9,"runner_id":"local","seed":"00000000000000ff","started_at":1800000060,"trigger_kind":"admin","window_end":1800003600,"window_start":1800000000},"schema":"fp-log/v1","time":1800000000,"type":"audit"}`},
		{LogEntryStateChange, StateChangeBody{Model: "model-a", Path: model.FpPathE2E, From: "healthy", To: "suspect", Reason: "audit_reject",
			PurityFlags: []string{"cache_absent"}, At: logTestNow, AuditLogIndexes: []int64{4}, BaselineLogIndex: 2},
			`{"body":{"at":1800000000,"audit_log_indexes":[4],"baseline_log_index":2,"from":"healthy","model":"model-a","path":"e2e","purity_flags":["cache_absent"],"reason":"audit_reject","to":"suspect"},"schema":"fp-log/v1","time":1800000000,"type":"state_change"}`},
		{LogEntryIncident, IncidentBody{IncidentID: 3, Model: "model-a", Event: "action", At: logTestNow, TriggerLogIndexes: []int64{4},
			Action: "channel_diagnosis", ChannelLabel: "1a2b3c4d", AuditLogIndex: 5, Result: judge.ResultReject, Note: "Diagnosed"},
			`{"body":{"action":"channel_diagnosis","at":1800000000,"audit_log_index":5,"channel_label":"1a2b3c4d","event":"action","incident_id":3,"model":"model-a","note":"Diagnosed","result":"REJECT","trigger_log_indexes":[4]},"schema":"fp-log/v1","time":1800000000,"type":"incident"}`},
		{LogEntryDrift, DriftBody{Model: "model-a", SourceType: SourceTypeOfficial, BaselineLogIndex: 2, MethodVersion: "v2", MethodLogIndex: 1,
			RunID: 11, CheckedAt: logTestNow, Layers: []AuditLayer{{Layer: LayerKBF, Role: AuditModeScored, P: new(0.4), Valid: true, N: 30, Detail: []byte(`{}`)}},
			PDrift: new(0.4), Decision: "pass", KBF: &DriftKBF{P0Registered: 0.05, K: 2, N: 30, P0Remeasured: 0.06}},
			`{"body":{"baseline_log_index":2,"checked_at":1800000000,"decision":"pass","kbf":{"k":2,"n":30,"p0_registered":0.05,"p0_remeasured":0.06},"layers":[{"detail":{},"layer":"kbf","n":30,"p":0.4,"role":"scored","valid":true}],"method_log_index":1,"method_version":"v2","model":"model-a","p_drift":0.4,"run_id":11,"source_type":"official"},"schema":"fp-log/v1","time":1800000000,"type":"drift"}`},
		{LogEntryEval, EvalBody{EvalID: 5, Model: "model-a", MethodVersion: "v2", MethodLogIndex: 1, BaselineLogIndex: 2,
			Source: EvalSourceE2EEvaluation, Environment: EvalEnvironmentLab, Scenario: "honest/l1", Criterion: "result:REJECT", N: 50,
			CIHi: 0.0582, PValues: []float64{0.2, 0.7}, Aborted: 1, DataSHA256: "ff",
			Bundle: &EvalBundleRef{SourceOrigin: "lab.example.test/fingerprint-log", SourceVKey: "lab+1+AQ", SourceCheckpointSize: 40,
				SourceCheckpointRoot: "11", SourceMethodVersion: "v3", SourceMethodLogIndex: 2, SourceBaselineLogIndexes: []int64{3}}},
			`{"body":{"aborted":1,"baseline_log_index":2,"bundle":{"source_baseline_log_indexes":[3],"source_checkpoint_root":"11","source_checkpoint_size":40,"source_method_log_index":2,"source_method_version":"v3","source_origin":"lab.example.test/fingerprint-log","source_vkey":"lab+1+AQ"},"ci_hi":0.0582,"ci_lo":0,"criterion":"result:REJECT","data_sha256":"ff","detections":0,"environment":"lab","eval_id":5,"method_log_index":1,"method_version":"v2","model":"model-a","n":50,"p_values":[0.2,0.7],"scenario":"honest/l1","source":"e2e_evaluation"},"schema":"fp-log/v1","time":1800000000,"type":"eval"}`},
		{LogEntryAnchor, AnchorBody{CheckpointSize: 12, CheckpointSHA256: "22",
			Rekor: &RekorAnchorRef{URL: "https://rekor.example.test", UUID: "33", LogIndex: 44, IntegratedTime: logTestNow},
			OTS:   []OTSAnchorRef{{Calendar: "https://ots.example.test", SubmittedAt: logTestNow}}},
			`{"body":{"checkpoint_sha256":"22","checkpoint_size":12,"ots":[{"calendar":"https://ots.example.test","submitted_at":1800000000}],"rekor":{"integrated_time":1800000000,"log_index":44,"url":"https://rekor.example.test","uuid":"33"}},"schema":"fp-log/v1","time":1800000000,"type":"anchor"}`},
		{LogEntryAnnotation, AnnotationBody{TargetLogIndex: 4, Note: "Re-checked <model-a> & \"quoted\"\nsecond line", At: logTestNow},
			`{"body":{"at":1800000000,"note":"Re-checked <model-a> & \"quoted\"\nsecond line","target_log_index":4},"schema":"fp-log/v1","time":1800000000,"type":"annotation"}`},
	}
	var commitIndex int64
	for _, c := range cases {
		var entry AppendedEntry
		err := model.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			entry, err = AppendLogEntryTx(tx, LogAppend{Type: c.typ, Body: c.body, Subject: "golden"})
			return err
		})
		require.NoError(t, err, c.typ)
		if c.typ == LogEntryBatchCommit {
			commitIndex = entry.Index
		}
		stored, err := model.GetFpLogEntry(entry.Index)
		require.NoError(t, err)
		assert.Equal(t, c.want, string(stored.CanonicalJSON), c.typ)
	}

	// Non-finite numbers and entries over 1 MiB are refused.
	size, _, err := LogTreeHead()
	require.NoError(t, err)
	for _, c := range []struct {
		name string
		a    LogAppend
		want error
	}{
		{"NaN", LogAppend{Type: LogEntryEval, Body: EvalBody{PValues: []float64{math.NaN()}}, Subject: "x"}, nil},
		{"over 1 MiB", LogAppend{Type: LogEntryAnnotation, Body: AnnotationBody{Note: strings.Repeat("a", MaxLogEntryBytes)}, Subject: "x"}, ErrLogEntryTooLarge},
	} {
		err := model.DB.Transaction(func(tx *gorm.DB) error {
			_, err := AppendLogEntryTx(tx, c.a)
			return err
		})
		require.Error(t, err, c.name)
		if c.want != nil {
			assert.ErrorIs(t, err, c.want, c.name)
		}
	}
	after, _, err := LogTreeHead()
	require.NoError(t, err)
	assert.Equal(t, size, after)
	requireLogConsistent(t)

	// The audit entry of a run cites the logged method, the baseline entry
	// made at activation and the batch commits.
	baseline := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: v2.Version, CapturedAt: logTestNow,
		Status: model.FpBaselineStatusBuilding, Data: model.LongText(testJSON(t, testBaselineData(t, "model-a"))), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, baseline))
	require.NoError(t, model.ActivateFpBaselineTx(baseline.Id, map[string]any{}, logActivatedBaselineTx))
	baseline, err = model.GetFpBaseline(baseline.Id)
	require.NoError(t, err)
	require.GreaterOrEqual(t, baseline.LogIndex, int64(0), "an activation after genesis logs the baseline")
	for _, b := range []model.FpProbeBatch{
		{BatchId: "kbf-1", Layer: LayerKBF, ModelKey: "model-a", Status: model.FpBatchStatusActive, CommitLogIndex: commitIndex},
		{BatchId: "fc-1", Layer: LayerFC, ModelKey: "model-a", Status: model.FpBatchStatusRetired, CommitLogIndex: commitIndex},
		{BatchId: "disguise-1", Layer: LayerDisguise, Status: model.FpBatchStatusActive},
		{BatchId: "kbf-draft", Layer: LayerKBF, ModelKey: "model-a", Status: model.FpBatchStatusDraft},
		{BatchId: "kbf-revealed", Layer: LayerKBF, ModelKey: "model-a", Status: model.FpBatchStatusRevealed, CommitLogIndex: commitIndex},
	} {
		require.NoError(t, model.CreateFpProbeBatch(model.DB, &b))
	}
	batchRefs := []AuditBatchRef{{BatchID: "kbf-1", Layer: LayerKBF, CommitLogIndex: commitIndex}, {BatchID: "fc-1", Layer: LayerFC, CommitLogIndex: commitIndex}}
	refs, err := AuditLogRefs(model.DB, v2.Version, baseline.Id, []string{"kbf-1", "disguise-1"})
	require.NoError(t, err)
	assert.Equal(t, AuditRefs{MethodLogIndex: v2.LogIndex, BaselineLogIndex: baseline.LogIndex, BaselineSource: SourceTypeOfficial,
		Batches: batchRefs[:1], ConfirmOfLogIndex: model.FpLogIndexNone}, refs)
	for name, args := range map[string]struct {
		version  string
		baseline int64
		batches  []string
	}{
		"method not logged":      {"v9", baseline.Id, nil},
		"baseline not logged":    {v2.Version, baseline.Id + 100, nil},
		"batch not committed":    {v2.Version, baseline.Id, []string{"kbf-draft"}},
		"batch retired":          {v2.Version, baseline.Id, []string{"kbf-1", "fc-1"}},
		"batch already revealed": {v2.Version, baseline.Id, []string{"kbf-revealed"}},
		"no such batch":          {v2.Version, baseline.Id, []string{"kbf-missing"}},
	} {
		_, err := AuditLogRefs(model.DB, args.version, args.baseline, args.batches)
		assert.ErrorIs(t, err, ErrAuditNotLoggable, name)
	}
	// The start gate reads with the run's start transaction: it sees that
	// transaction's own writes (and on SQLite, with its one connection, a
	// read outside the transaction would wait for it forever).
	errRollback := errors.New("roll back")
	var inStart AuditRefs
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.FpProbeBatch{}).Where("batch_id = ?", "fc-1").Update("status", model.FpBatchStatusActive).Error; err != nil {
			return err
		}
		refs, err := AuditLogRefs(tx, v2.Version, baseline.Id, []string{"kbf-1", "fc-1", "disguise-1"})
		if err != nil {
			return err
		}
		inStart = refs
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	assert.Equal(t, batchRefs, inStart.Batches)

	run := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: "model-a", RunnerId: "local", MethodVersion: v2.Version,
		BaselineId: baseline.Id, BatchIds: `["kbf-1","fc-1","disguise-1"]`, StartedAt: logTestNow + 60, FinishedAt: logTestNow + 3000,
		Status: model.FpRunStatusSucceeded, Result: judge.ResultReject, PAudit: 0.0004, ValidLayers: 2, DecisionReason: "p_audit_below_alpha",
		NetworkPolicy: model.FpNetworkPolicyPublic, ScheduledAt: logTestNow + 30, WindowEnd: logTestNow + 3600, Seed: "00000000000000ff",
		PlanHash: strings.Repeat("ab", 32), TriggerKind: "schedule", ProbesSent: 40, LogIndex: model.FpLogIndexNone,
		PurityFlags: `[{"name":"usage_missing","value":0.6},{"name":"cache_absent","value":null}]`,
		MixEstimate: `{"eps":0.4,"lo":0.2,"hi":0.6,"g1_source":"attributed"}`, Attribution: `{"top":"model-b","ok":true}`}
	require.NoError(t, model.CreateFpRun(run))
	record := AuditRecord{Version: AuditRecordVersionV1, Seed: run.Seed, PlanHash: run.PlanHash, WindowStart: logTestNow + 30,
		WindowEnd: logTestNow + 3600, ClientProfile: "admin-only-profile",
		Modes:    AuditModes{L1: AuditModeFlagOnly, Lineup: AuditModeAdvisory, L0: AuditModeHard},
		KBF:      &AuditKBF{BatchID: "kbf-1", Result: judge.KBFResult{N: 30, K: 9, P: 0.0002}},
		FC:       &AuditFC{BatchID: "fc-1", Result: judge.FCResult{P: 0.03, Questions: 16}},
		Lineup:   &AuditLineup{BatchID: "lineup-1", Evidence: AuditModeAdvisory, Result: judge.LineupResult{Invalid: 3, P: 1, Inconclusive: true}},
		L1:       &AuditL1{Mode: AuditModeFlagOnly, Result: judge.L1Result{Outcome: judge.L1Mismatch, Compared: 4}},
		L0:       &AuditL0{Verdict: string(probe.L0Verified), Mode: AuditModeHard},
		Decision: judge.Decision{Result: judge.ResultReject, HardEvidence: []string{judge.HardL1Mismatch, judge.HardL0Failed}}}
	rows := []model.FpProbeResult{
		{Layer: LayerKBF, Source: sourceAudited, ProbeId: "k1", AnswerNorm: "46", Valid: true, Match: 1, InputTokens: 20, OutputTokens: 3},
		{Layer: LayerKBF, Source: sourceAudited, ProbeId: "k2", RequestIdx: 1, AnswerNorm: "12", Valid: true, LatencyMs: 900},
		{Layer: LayerFC, Source: sourceAudited, ProbeId: "q1", Round: 1, AnswerNorm: "red", Valid: true, Category: "red", RankU: 0.25},
		{Layer: LayerKBF, Source: sourceDrift, ProbeId: "k1", AnswerNorm: "46", Valid: true, Match: 1},
		{Layer: LayerKBF, Source: "filler", ProbeId: "f1", AnswerNorm: "x"},
	}
	audit, appended, err := AppendForSubject(ctx, nil, func(tx *gorm.DB) (LogAppend, error) {
		return NewAuditEntry(tx, run, record, rows)
	}, func(tx *gorm.DB, e AppendedEntry) error {
		return model.SetFpLogIndex(tx, &model.FpRun{}, run.Id, e.Index)
	})
	require.NoError(t, err)
	require.True(t, appended)
	runIndex, err := model.GetFpRunLogIndex(model.DB, run.Id)
	require.NoError(t, err)
	assert.Equal(t, audit.Index, runIndex)
	stored, err := model.GetFpLogEntry(audit.Index)
	require.NoError(t, err)
	assert.Equal(t, [3]string{string(LogEntryAudit), fmt.Sprintf("run:%d", run.Id), "model-a"}, [3]string{stored.Type, stored.Subject, stored.ModelKey})
	assert.NotContains(t, string(stored.CanonicalJSON), "admin-only-profile")
	digest, err := ProbeResultsRoot(rows)
	require.NoError(t, err)
	body := logEntryBody[AuditBody](t, *stored)
	var layers []string
	for _, l := range body.Layers {
		layers = append(layers, fmt.Sprintf("%s %s valid=%v n=%d p=%v", l.Layer, l.Role, l.Valid, l.N, l.P != nil))
	}
	assert.Equal(t, []string{"kbf scored valid=true n=30 p=true", "fc scored valid=true n=16 p=true", "lineup advisory valid=false n=0 p=false",
		"l1 flag_only valid=true n=4 p=false", "l0 hard valid=true n=1 p=false"}, layers)
	body.Layers = nil
	assert.Equal(t, AuditBody{RunID: run.Id, Kind: model.FpRunKindE2E, Path: model.FpPathE2E, TriggerKind: "schedule", Model: "model-a",
		RunnerID: "local", NetworkPolicy: model.FpNetworkPolicyPublic, MethodVersion: v2.Version, MethodLogIndex: v2.LogIndex,
		BaselineLogIndex: baseline.LogIndex, BaselineSource: SourceTypeOfficial, Batches: batchRefs, ConfirmOfLogIndex: model.FpLogIndexNone,
		Seed: run.Seed, PlanHash: run.PlanHash, WindowStart: logTestNow + 30, WindowEnd: logTestNow + 3600, StartedAt: logTestNow + 60,
		FinishedAt: logTestNow + 3000, ProbesSent: 40, Result: judge.ResultReject, DecisionReason: "p_audit_below_alpha", PAudit: new(0.0004),
		HardEvidence: []string{judge.HardL0Failed, judge.HardL1Mismatch}, PurityFlags: []PurityFlag{{Flag: "cache_absent"}, {Flag: "usage_missing", Value: 0.6}},
		Mix: &MixPublic{Eps: new(0.4), Lo: 0.2, Hi: 0.6, G1Source: "attributed"}, Attribution: new("model-b"), Results: digest}, body)

	// A confirm run cites the logged run it confirms.
	confirm := *run
	confirm.Kind, confirm.ConfirmOf = model.FpRunKindConfirm, run.Id
	confirmRefs, err := RunLogRefs(model.DB, &confirm)
	require.NoError(t, err)
	assert.Equal(t, audit.Index, confirmRefs.ConfirmOfLogIndex)

	// Lab and drift runs are never audit entries; refs that cannot be
	// resolved and a run without an audit result are refused.
	unlogged := &model.FpRun{Kind: model.FpRunKindE2E, ModelKey: "model-a", Status: model.FpRunStatusSucceeded, LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpRun(unlogged))
	for _, c := range []struct {
		name        string
		edit        func(r *model.FpRun)
		notLoggable bool
	}{
		{"lab run", func(r *model.FpRun) { r.NetworkPolicy = model.FpNetworkPolicyLab }, false},
		{"drift run", func(r *model.FpRun) { r.Kind = model.FpRunKindDrift }, false},
		{"registration run", func(r *model.FpRun) { r.Kind = model.FpRunKindBaseline }, false},
		{"no audit result", func(r *model.FpRun) { r.Result = "ABORTED" }, false},
		{"uncommitted batch", func(r *model.FpRun) { r.BatchIds = `["kbf-draft"]` }, true},
		{"unlogged baseline", func(r *model.FpRun) { r.BaselineId += 100 }, true},
		{"confirm of an unlogged run", func(r *model.FpRun) { r.Kind, r.ConfirmOf = model.FpRunKindConfirm, unlogged.Id }, true},
		{"confirm of no run", func(r *model.FpRun) { r.Kind, r.ConfirmOf = model.FpRunKindConfirm, unlogged.Id+100 }, true},
	} {
		r := *run
		c.edit(&r)
		_, err := NewAuditEntry(model.DB, &r, record, rows)
		require.Error(t, err, c.name)
		assert.Equal(t, c.notLoggable, errors.Is(err, ErrAuditNotLoggable), c.name)
	}

	// A stopped run is INCONCLUSIVE with its decision reason as the abort
	// reason, and without a p-value when no layer was valid.
	stopped := *run
	stopped.Status, stopped.Result, stopped.DecisionReason, stopped.ValidLayers = model.FpRunStatusCancelled, judge.ResultInconclusive, "budget_exhausted", 0
	stoppedEntry, err := NewAuditEntry(model.DB, &stopped, AuditRecord{Version: AuditRecordVersionV1, Stop: "budget_exhausted"}, nil)
	require.NoError(t, err)
	stoppedBody := stoppedEntry.Body.(AuditBody)
	emptyRoot := sha256.Sum256(nil)
	assert.Equal(t, [3]string{judge.ResultInconclusive, "budget_exhausted", "budget_exhausted"}, [3]string{stoppedBody.Result, stoppedBody.DecisionReason, stoppedBody.AbortReason})
	assert.Nil(t, stoppedBody.PAudit)
	assert.Equal(t, []AuditLayer{}, stoppedBody.Layers)
	assert.Equal(t, ResultsDigest{Count: 0, Root: hex.EncodeToString(emptyRoot[:]), Scheme: ResultsDigestSchemeV1}, stoppedBody.Results)

	// A channel run carries its channel's anonymous label, never its id.
	channelRun := *run
	channelRun.Kind, channelRun.Path, channelRun.ChannelId = model.FpRunKindChannel, model.FpPathChannel, 4242
	channelEntry, err := NewAuditEntry(model.DB, &channelRun, record, rows)
	require.NoError(t, err)
	label, err := ChannelLabel(model.DB, 4242)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{8}$`, label)
	assert.Equal(t, label, channelEntry.Body.(AuditBody).ChannelLabel)
	canonical, err := CanonicalJSON(LogEnvelope{Body: channelEntry.Body})
	require.NoError(t, err)
	assert.NotContains(t, string(canonical), "channel_id")

	// A run cites the baseline entry in force when it started. Entry times
	// never go back, so they can run ahead of the clock that stamped a
	// run's start: a run that started before every entry of its baseline
	// cites the first one, which its start gate saw.
	lf.now.Store(logTestNow + 1000)
	revisedRow := *baseline
	revisedRow.SourceType = SourceTypeOpenRouter
	var revised AppendedEntry
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		a, err := newBaselineAppend(&revisedRow, v2, v2.LogIndex, baseline.LogIndex)
		if err != nil {
			return err
		}
		revised, err = AppendLogEntryTx(tx, a)
		return err
	}))
	for _, c := range []struct {
		started int64
		index   int64
		source  string
	}{
		{logTestNow - 1, baseline.LogIndex, SourceTypeOfficial},
		{logTestNow, baseline.LogIndex, SourceTypeOfficial},
		{logTestNow + 999, baseline.LogIndex, SourceTypeOfficial},
		{logTestNow + 1000, revised.Index, SourceTypeOpenRouter},
	} {
		r := *run
		r.StartedAt = c.started
		refs, err := RunLogRefs(model.DB, &r)
		require.NoError(t, err)
		assert.Equal(t, [2]any{c.index, c.source}, [2]any{refs.BaselineLogIndex, refs.BaselineSource}, "started at %d", c.started)
	}

	// The results digest is the RFC 6962 root of the audited and channel
	// rows' canonical leaves in a fixed order: independent of the row
	// order, blind to drift and other rows and to timing columns.
	assert.Equal(t, 3, digest.Count)
	leaves := [][]byte{
		[]byte(`{"answer_norm":"red","cached_tokens":0,"category":"red","input_tokens":0,"layer":"fc","match":0,"output_tokens":0,"probe_id":"q1","rank_u":0.25,"reasoning_tokens":0,"request_idx":0,"round":1,"sample_idx":0,"signature_check":"","source":"audited","valid":true}`),
		[]byte(`{"answer_norm":"46","cached_tokens":0,"category":"","input_tokens":20,"layer":"kbf","match":1,"output_tokens":3,"probe_id":"k1","rank_u":0,"reasoning_tokens":0,"request_idx":0,"round":0,"sample_idx":0,"signature_check":"","source":"audited","valid":true}`),
		[]byte(`{"answer_norm":"12","cached_tokens":0,"category":"","input_tokens":0,"layer":"kbf","match":0,"output_tokens":0,"probe_id":"k2","rank_u":0,"reasoning_tokens":0,"request_idx":1,"round":0,"sample_idx":0,"signature_check":"","source":"audited","valid":true}`),
	}
	root := MerkleRoot(leaves)
	assert.Equal(t, hex.EncodeToString(root[:]), digest.Root)
	reordered := slices.Clone(rows)
	slices.Reverse(reordered)
	reordered[0].AnswerNorm, reordered[1].ProbeId = "other", "f2" // the filler and drift rows
	reordered[2].LatencyMs, reordered[2].TtftMs = 1, 2
	reorderedDigest, err := ProbeResultsRoot(reordered)
	require.NoError(t, err)
	assert.Equal(t, digest, reorderedDigest)
	reordered[3].AnswerNorm = "13"
	changedDigest, err := ProbeResultsRoot(reordered)
	require.NoError(t, err)
	assert.NotEqual(t, digest.Root, changedDigest.Root)
	requireLogConsistent(t)
}

// TestLogGenesisBackfill creates a log over lab-shaped rows: three method
// versions (the third active), a superseded baseline on the second, a
// derived baseline active on the third with calibration and imported
// evaluations, and unlogged batches. Genesis refuses without audits
// enabled or without keys, then logs exactly the keys, the active method,
// the active baseline and its calibration evaluations, in that order,
// writing each index back, and signs the first checkpoint; a second
// genesis is refused. Later activations are logged by their activation or,
// when they missed the log, by ReconcileLog.
func TestLogGenesisBackfill(t *testing.T) {
	useTestDatabase(t)
	f := useTestLog(t)
	ctx := context.Background()
	s := operation_setting.GetFingerprintSetting()

	for i := range 3 {
		def := *s
		def.KBFBatchSize += 2 - i
		_, err := ActivateMethod(CurrentMethodDefinition(&def), logTestNow-int64(300-100*i))
		require.NoError(t, err)
	}
	versions, err := model.ListFpMethodVersions()
	require.NoError(t, err)
	require.Len(t, versions, 3)
	data := testBaselineData(t, "model-a")
	superseded := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: "v2", CapturedAt: logTestNow - 200,
		Status: model.FpBaselineStatusSuperseded, Data: model.LongText(testJSON(t, data)), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, superseded))
	data["derivation"] = map[string]any{"rule": "fc_empty_invalid_v1", "from_baseline_id": superseded.Id}
	data["fc"].(map[string]any)["empty_rule"] = "invalid"
	derivedData := testJSON(t, data)
	report := CalibrationReport{
		Honest: CalibrationScenario{Runs: 200, PassRate: 0.9, Layers: map[string]CalibrationLayer{
			judge.LayerKBF: {Valid: 200}, judge.LayerFC: {Valid: 190}}},
		Acceptance:  CalibrationAcceptance{FPR: 0.005, FPRUpper95: 0.0236},
		Distinguish: map[string]float64{"model-b": 0.97},
	}
	derived := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: "v3", CapturedAt: logTestNow - 100,
		Status: model.FpBaselineStatusActive, Data: model.LongText(derivedData), Calibration: model.LongText(testJSON(t, report)),
		LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, derived))
	other := &model.FpBaseline{ModelKey: "model-b", SourceType: SourceTypeOfficial, MethodVersion: "v3", CapturedAt: logTestNow - 50,
		Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, testBaselineData(t, "model-b"))), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, other))
	evals := []model.FpEvalResult{
		{MethodVersion: "v3", BaselineId: derived.Id, Scenario: "honest", N: 200, Detections: 1, CiLo: 0.0001, CiHi: 0.0276,
			FprValues: `{"p_audit":[0.5,0.01,0.2],"kbf":[0.3],"fc":[]}`, Detail: `{"scenario":"honest","runs":200}`},
		{MethodVersion: "v3", BaselineId: derived.Id, Scenario: "substitution/model-b", N: 100, Detections: 97, CiLo: 0.91, CiHi: 0.99,
			FprValues: `{"p_audit":[0.001]}`, Detail: `{"source":"calibration"}`},
		{MethodVersion: "v3", BaselineId: derived.Id, Scenario: "honest/l1", N: 50, Detail: `{"source":"e2e_evaluation","environment":"lab"}`},
		{MethodVersion: "v2", BaselineId: superseded.Id, Scenario: "honest", N: 200},
		{MethodVersion: "v3", BaselineId: other.Id, Scenario: "honest", N: 100, CiHi: 0.03, FprValues: `{"p_audit":[0.4]}`},
	}
	require.NoError(t, model.InsertFpEvalResults(model.DB, evals))
	for _, b := range []model.FpProbeBatch{
		{BatchId: "kbf-draft", Layer: LayerKBF, ModelKey: "model-a", BaselineId: derived.Id, Status: model.FpBatchStatusDraft},
		{BatchId: "kbf-discarded", Layer: LayerKBF, ModelKey: "model-a", BaselineId: superseded.Id, Status: model.FpBatchStatusDiscarded},
	} {
		require.NoError(t, model.CreateFpProbeBatch(model.DB, &b))
	}

	// Genesis needs audits enabled, the log key and the anchor key; a
	// refusal writes nothing.
	setFingerprintOptions(t, map[string]string{"enabled": "false"})
	_, err = InitLog(ctx)
	require.ErrorIs(t, err, errLogNeedsEnabled)
	setFingerprintOptions(t, map[string]string{"enabled": "true"})
	t.Setenv(EnvLogSigningKey, "")
	_, err = InitLog(ctx)
	require.ErrorIs(t, err, ErrLogSignerMissing)
	t.Setenv(EnvLogSigningKey, f.key.skey)
	t.Setenv(EnvAnchorKey, "")
	_, err = InitLog(ctx)
	require.ErrorIs(t, err, ErrAnchorKeyMissing)
	t.Setenv(EnvAnchorKey, f.anchor)
	state, err := model.GetFpLogState(model.DB)
	require.NoError(t, err)
	require.Nil(t, state)

	result, err := InitLog(ctx)
	require.NoError(t, err)
	anchor, err := LoadAnchorSigner()
	require.NoError(t, err)
	entries := requireLogConsistent(t)
	_, root, err := LogTreeHead()
	require.NoError(t, err)
	assert.Equal(t, LogInitResult{Origin: logTestOrigin, TreeSize: 7, RootHash: hex.EncodeToString(root[:]), LogVKey: f.key.vkey,
		AnchorKeyID: anchor.KeyID, Backfilled: LogBackfill{Methods: 1, Baselines: 2, Evals: 3}}, result)
	var order []string
	for _, e := range entries {
		order = append(order, e.Type+" "+e.Subject+" "+e.ModelKey)
	}
	baselineSubjectOf := fmt.Sprintf("baseline:%d", derived.Id)
	otherSubject := fmt.Sprintf("baseline:%d", other.Id)
	assert.Equal(t, []string{"keys keys:genesis ", "method method:v3 ", "baseline " + baselineSubjectOf + " model-a",
		"baseline " + otherSubject + " model-b", "eval " + baselineSubjectOf + " model-a", "eval " + baselineSubjectOf + " model-a",
		"eval " + otherSubject + " model-b"}, order, "methods, then baselines, then their evaluations")

	state, err = model.GetFpLogState(model.DB)
	require.NoError(t, err)
	assert.Equal(t, LogKeysBody{Origin: logTestOrigin, LogVerifierKeys: []string{f.key.vkey},
		AnchorKeys: []AnchorKey{{Algorithm: AnchorKeyAlgorithm, PublicKeyDER: base64.StdEncoding.EncodeToString(anchor.PublicDER), KeyID: anchor.KeyID}},
		Change:     LogKeysGenesis, LabelScheme: LogLabelScheme, LabelKeyCommitment: state.LabelKeyCommitment,
		Rekor: &RekorTarget{URL: s.LogRekorURL, LogID: s.LogRekorLogID}, OTSCalendars: s.OTSCalendars()}, logEntryBody[LogKeysBody](t, entries[0]))
	assert.Regexp(t, `^[0-9a-f]{64}$`, state.LabelKeyCommitment)
	assert.True(t, strings.HasPrefix(state.LabelKeyEnc, sealedPrefix), "the label key is stored sealed")

	method := logEntryBody[MethodBody](t, entries[1])
	assert.Equal(t, [2]string{"v3", "v2"}, [2]string{method.Version, method.SupersedesVersion})
	canonicalData, err := CanonicalJSON(common.RawMessage(derivedData))
	require.NoError(t, err)
	dataSum := sha256.Sum256(canonicalData)
	baselineBody := logEntryBody[BaselineBody](t, entries[2])
	assert.Equal(t, BaselineBody{BaselineID: derived.Id, Model: "model-a", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI,
		Protocol: string(ProtocolOpenAIChat), MethodVersion: "v3", MethodLogIndex: 1, CapturedAt: logTestNow - 100,
		Profile: baselineBody.Profile, DataSHA256: hex.EncodeToString(dataSum[:]), L1: map[string]int{"tok_a": 5, "tok_b": 9},
		KBF: &BaselineKBFPublic{P0: 0.08, KSelf: 1, NSelf: 60, R0: 0.03, ItemsPerRequest: 1, BatchSize: s.KBFBatchSize},
		FC:  &BaselineFCPublic{Questions: 16, Batches: []string{"fc-1"}, EmptyRule: "invalid"},
		Calibration: CalibrationPublic{HonestRuns: 200, HonestFPR: 0.005, HonestFPRUpper95: 0.0236, PassRate: 0.9, Activatable: true,
			Distinguish: map[string]float64{"model-b": 0.97}},
		SupersedesLogIndex: model.FpLogIndexNone, Revision: "fc_empty_invalid_v1"}, baselineBody)
	assert.JSONEq(t, testJSON(t, DefaultReferenceProfile(VendorOpenAI, SourceTypeOfficial, false)), string(baselineBody.Profile))
	for i, want := range []EvalBody{
		{EvalID: evals[0].Id, Model: "model-a", BaselineLogIndex: 2, Scenario: "honest", N: 200, Detections: 1, CILo: 0.0001, CIHi: 0.0276,
			PValues: []float64{0.01, 0.2, 0.5}},
		{EvalID: evals[1].Id, Model: "model-a", BaselineLogIndex: 2, Scenario: "substitution/model-b", N: 100, Detections: 97, CILo: 0.91, CIHi: 0.99,
			PValues: []float64{0.001}},
		{EvalID: evals[4].Id, Model: "model-b", BaselineLogIndex: 3, Scenario: "honest", N: 100, CIHi: 0.03, PValues: []float64{0.4}},
	} {
		want.MethodVersion, want.MethodLogIndex = "v3", 1
		want.Source, want.Environment, want.Criterion = EvalSourceCalibration, EvalEnvironmentSimulation, "result:REJECT"
		assert.Equal(t, want, logEntryBody[EvalBody](t, entries[4+i]))
	}

	// Each index is written back; nothing else is logged.
	logIndexes := map[string]int64{}
	stored, err := model.ListFpMethodVersions()
	require.NoError(t, err)
	for _, v := range stored {
		logIndexes[v.Version] = v.LogIndex
	}
	for name, b := range map[string]*model.FpBaseline{"superseded": superseded, "derived": derived, "model-b": other} {
		row, err := model.GetFpBaseline(b.Id)
		require.NoError(t, err)
		logIndexes["baseline "+name] = row.LogIndex
	}
	for i := range evals {
		var row model.FpEvalResult
		require.NoError(t, model.DB.First(&row, evals[i].Id).Error)
		logIndexes[fmt.Sprintf("eval %d", i)] = row.LogIndex
	}
	assert.Equal(t, map[string]int64{"v1": -1, "v2": -1, "v3": 1, "baseline superseded": -1, "baseline derived": 2, "baseline model-b": 3,
		"eval 0": 4, "eval 1": 5, "eval 2": -1, "eval 3": -1, "eval 4": 6}, logIndexes)
	checkpoint, err := model.GetLatestFpCheckpoint()
	require.NoError(t, err)
	require.NotNil(t, checkpoint)
	assert.Equal(t, [2]any{int64(7), result.RootHash}, [2]any{checkpoint.TreeSize, checkpoint.RootHash})

	_, err = InitLog(ctx)
	require.ErrorIs(t, err, ErrLogAlreadyInitialized)

	// After genesis a baseline activation logs the baseline in its own
	// transaction, superseding the derived baseline's entry.
	next := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: "v3", CapturedAt: logTestNow,
		Status: model.FpBaselineStatusBuilding, Data: model.LongText(testJSON(t, testBaselineData(t, "model-a"))), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, next))
	require.NoError(t, model.ActivateFpBaselineTx(next.Id, map[string]any{}, logActivatedBaselineTx))
	entries = requireLogConsistent(t)
	require.Len(t, entries, 8)
	nextBody := logEntryBody[BaselineBody](t, entries[7])
	assert.Equal(t, [4]any{next.Id, int64(2), "other", ""}, [4]any{nextBody.BaselineID, nextBody.SupersedesLogIndex, nextBody.FC.EmptyRule, nextBody.Revision})

	// Activations that committed without seeing the log (while genesis ran)
	// are logged by ReconcileLog, exactly once.
	late := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: "v3", CapturedAt: logTestNow,
		Status: model.FpBaselineStatusBuilding, Data: model.LongText(testJSON(t, testBaselineData(t, "model-a"))), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, late))
	require.NoError(t, model.ActivateFpBaseline(late.Id, map[string]any{}))
	stored, err = model.ListFpMethodVersions()
	require.NoError(t, err)
	def := *s
	def.KBFBatchSize += 5
	v4, existing, err := nextMethodVersion(CurrentMethodDefinition(&def), stored, logTestNow)
	require.NoError(t, err)
	require.False(t, existing)
	require.NoError(t, model.ActivateFpMethodVersion(v4))
	done, err := ReconcileLog(ctx)
	require.NoError(t, err)
	assert.Equal(t, LogBackfill{Methods: 1, Baselines: 1}, done)
	done, err = ReconcileLog(ctx)
	require.NoError(t, err)
	assert.Equal(t, LogBackfill{}, done)
	entries = requireLogConsistent(t)
	require.Len(t, entries, 10)
	assert.Equal(t, [2]string{"method:v4", "v3"}, [2]string{entries[8].Subject, logEntryBody[MethodBody](t, entries[8]).SupersedesVersion})
	lateBody := logEntryBody[BaselineBody](t, entries[9])
	assert.Equal(t, [2]any{late.Id, int64(7)}, [2]any{lateBody.BaselineID, lateBody.SupersedesLogIndex})

	// A registration's activation that loses an append race is retried as
	// a whole: the baseline is active and logged once.
	registered := &model.FpBaseline{ModelKey: "model-b", SourceType: SourceTypeOfficial, MethodVersion: "v4", CapturedAt: logTestNow,
		Status: model.FpBaselineStatusBuilding, Data: model.LongText(testJSON(t, testBaselineData(t, "model-b"))), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, registered))
	registration := &model.FpRun{Kind: model.FpRunKindBaseline, ModelKey: "model-b", BaselineId: registered.Id, Status: model.FpRunStatusRunning,
		LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpRun(registration))
	moveLogTree := moveLogTreeOnNextAppend(t)
	moveLogTree.Store(true)
	r := &registrationRun{ctx: ctx, deps: CurrentDeps(), run: registration, plan: RegistrationPlan{Activates: true},
		state: registrationState{Activatable: true}, budget: &registrationBudget{}}
	require.NoError(t, r.activate())
	assert.False(t, moveLogTree.Load(), "the first attempt lost the race")
	registered, err = model.GetFpBaseline(registered.Id)
	require.NoError(t, err)
	entries = requireLogConsistent(t)
	require.Len(t, entries, 11)
	assert.Equal(t, [3]any{model.FpBaselineStatusActive, int64(10), fmt.Sprintf("baseline:%d", registered.Id)},
		[3]any{registered.Status, registered.LogIndex, entries[10].Subject})

	// An activation that stays unlogged (its reconciliation failed) is
	// logged by the next checkpoint at the latest, which then covers it.
	missed := &model.FpBaseline{ModelKey: "model-b", SourceType: SourceTypeOfficial, MethodVersion: "v4", CapturedAt: logTestNow,
		Status: model.FpBaselineStatusBuilding, Data: model.LongText(testJSON(t, testBaselineData(t, "model-b"))), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, missed))
	require.NoError(t, model.ActivateFpBaseline(missed.Id, map[string]any{}))
	signed, err := SignCheckpoint(ctx)
	require.NoError(t, err)
	missed, err = model.GetFpBaseline(missed.Id)
	require.NoError(t, err)
	entries = requireLogConsistent(t)
	require.Len(t, entries, 12)
	assert.Equal(t, [3]any{int64(11), fmt.Sprintf("baseline:%d", missed.Id), int64(10)},
		[3]any{missed.LogIndex, entries[11].Subject, logEntryBody[BaselineBody](t, entries[11]).SupersedesLogIndex})
	assert.Equal(t, [2]any{int64(12), true}, [2]any{signed.TreeSize, signed.Created})
}

// TestCheckpointSigning checks the checkpoints and the key handling: the
// exact C2SP signed note, no new row for an unchanged tree, the self-check
// and key refusals with their root notices (through NotifyRoot: the
// fp_admin_notices row and one notice of a kind a day), key files (a
// readable file is reported once and still used, a sealed file opens only
// with its data key), the dual-signed key rotation, the anchor key change,
// the public key ranges, that no key material reaches the server log, and
// keygen.
func TestCheckpointSigning(t *testing.T) {
	useTestDatabase(t)
	f := useTestLog(t)
	serverLog := captureServerLog(t)
	ctx := context.Background()
	// The key text of key 2 contains "+" (seed byte 0x3e).
	key2 := newLogTestKey(t, 0x3e, logTestOrigin)
	anchor2 := newAnchorTestKey(t, 0x22)
	verifier1, err := note.NewVerifier(f.key.vkey)
	require.NoError(t, err)
	verifier2, err := note.NewVerifier(key2.vkey)
	require.NoError(t, err)
	signer1, err := note.NewSigner(f.key.skey)
	require.NoError(t, err)
	anchor1, err := LoadAnchorSigner()
	require.NoError(t, err)

	// Genesis signs the first checkpoint: the exact C2SP note.
	_, err = GetLogCheckpoint()
	require.ErrorIs(t, err, ErrLogNotInitialized)
	_, err = InitLog(ctx)
	require.NoError(t, err)
	_, root, err := LogTreeHead()
	require.NoError(t, err)
	text := fmt.Sprintf("%s\n1\n%s\n", logTestOrigin, base64.StdEncoding.EncodeToString(root[:]))
	signed, err := note.Sign(&note.Note{Text: text}, signer1)
	require.NoError(t, err)
	first, err := GetLogCheckpoint()
	require.NoError(t, err)
	assert.Equal(t, LogCheckpointView{TreeSize: 1, RootHash: hex.EncodeToString(root[:]), SignedNote: string(signed), CreatedAt: logTestNow}, first)
	assert.True(t, strings.HasPrefix(first.SignedNote, text+"\n— "+logTestOrigin+" "))
	opened, err := note.Open([]byte(first.SignedNote), note.VerifierList(verifier1))
	require.NoError(t, err)
	assert.Equal(t, text, opened.Text)

	// An unchanged tree gets no new row; a grown one a checkpoint whose tree
	// extends the last.
	result, err := SignCheckpoint(ctx)
	require.NoError(t, err)
	assert.False(t, result.Created)
	appendTestAnnotation(t, "one")
	appendTestAnnotation(t, "two")
	result, err = SignCheckpoint(ctx)
	require.NoError(t, err)
	assert.Equal(t, [2]any{int64(3), true}, [2]any{result.TreeSize, result.Created})
	checkpoints, err := ListLogCheckpoints(0, 0)
	require.NoError(t, err)
	require.Len(t, checkpoints, 2)
	oldRoot, err := parseLogHash(checkpoints[0].RootHash)
	require.NoError(t, err)
	newRoot, err := parseLogHash(checkpoints[1].RootHash)
	require.NoError(t, err)
	consistency, err := ProveConsistency(1, 3)
	require.NoError(t, err)
	require.NoError(t, tlog.CheckTree(consistency, 3, newRoot, 1, oldRoot))
	assert.Empty(t, f.takeNotices())

	// A corrupted stored hash fails the self-check: nothing is signed and
	// the root is told.
	appendTestAnnotation(t, "three")
	var top model.FpLogHash
	require.NoError(t, model.DB.Order("storage_index DESC").First(&top).Error)
	require.NoError(t, model.DB.Model(&model.FpLogHash{}).Where("storage_index = ?", top.StorageIndex).Update("hash", strings.Repeat("00", 32)).Error)
	_, err = SignCheckpoint(ctx)
	require.ErrorIs(t, err, errLogSelfCheckFailed)
	assert.Equal(t, []string{"log_self_check_failed/log/map[Size:4]"}, f.takeNotices())
	_, err = GetLogCheckpointBySize(4)
	key, _ := fpMessageKey(t, err)
	assert.Equal(t, "Checkpoint {{size}} was not found", key)
	require.NoError(t, model.DB.Model(&model.FpLogHash{}).Where("storage_index = ?", top.StorageIndex).Update("hash", top.Hash).Error)

	// Key problems refuse with fixed sentences and tell the root.
	otherOrigin := newLogTestKey(t, 9, "other.example.test/fingerprint-log")
	for _, c := range []struct {
		name, value, file, notice, key string
	}{
		{"key of another origin", otherOrigin.skey, "", "mismatch",
			"The transparency log signing key belongs to {{name}}, but the log origin is {{origin}}"},
		{"malformed key", "PRIVATE+KEY+" + logTestOrigin + "+00000000+bm90LWEta2V5", "", "missing", "The transparency log signing key is malformed"},
		{"value and file", f.key.skey, "/nonexistent/key", "missing", "Set either {{name}} or {{name}}_FILE, not both"},
		{"unreadable file", "", filepath.Join(t.TempDir(), "absent.key"), "missing", "The key file named by {{name}} cannot be read"},
		{"no key", "", "", "missing", "The transparency log signing key is not configured"},
	} {
		t.Setenv(EnvLogSigningKey, c.value)
		t.Setenv(EnvLogSigningKeyFile, c.file)
		_, err := SignCheckpoint(ctx)
		key, _ := fpMessageKey(t, err)
		assert.Equal(t, c.key, key, c.name)
		assert.NotContains(t, err.Error(), "bm90LWEta2V5", c.name)
		assert.NotContains(t, err.Error(), "absent.key", c.name)
		assert.Equal(t, []string{"log_key_problem/log/map[Problem:" + c.notice + "]"}, f.takeNotices(), c.name)
	}
	t.Setenv(EnvLogSigningKeyFile, "")

	// Through the real notice path a refusal reaches root once a day per
	// kind: the fp_admin_notices row holds the params, and a second notice
	// of the kind within 24 hours, with other params too, is not sent.
	require.NoError(t, i18n.Init())
	recorder, clock := logRootNotice, f.now.Load()
	var sent []string
	d := CurrentDeps()
	d.NotifyRoot = func(notifyType string, render func(lang string) (string, string)) int {
		subject, content := render(i18n.LangEn)
		sent = append(sent, notifyType+": "+subject+": "+content)
		return 1
	}
	Configure(d)
	logRootNotice = NotifyRoot
	adminNotices := func() []string {
		var rows []model.FpAdminNotice
		require.NoError(t, model.DB.Order("id").Find(&rows).Error)
		var out []string
		for _, row := range rows {
			out = append(out, fmt.Sprintf("%s/%s/%d/%d/%s", row.Kind, row.Subject, row.LastSentAt, row.SentCount, row.LastDetail))
		}
		return out
	}
	const keyProblem = "fingerprint_log_key_problem: Model fingerprint audit: transparency log signing key problem: " +
		"The transparency log signing key cannot be used (%s), so no checkpoint is signed until it is fixed."
	t.Setenv(EnvLogSigningKey, otherOrigin.skey)
	for range 2 {
		_, err = SignCheckpoint(ctx)
		require.ErrorContains(t, err, "other.example.test/fingerprint-log")
	}
	t.Setenv(EnvLogSigningKey, "")
	_, err = SignCheckpoint(ctx)
	require.ErrorIs(t, err, ErrLogSignerMissing)
	t.Setenv(EnvLogSigningKey, f.key.skey)
	require.NoError(t, model.DB.Model(&model.FpLogHash{}).Where("storage_index = ?", top.StorageIndex).Update("hash", strings.Repeat("00", 32)).Error)
	_, err = SignCheckpoint(ctx)
	require.ErrorIs(t, err, errLogSelfCheckFailed)
	assert.Equal(t, []string{
		fmt.Sprintf(keyProblem, "mismatch"),
		"fingerprint_log_self_check_failed: Model fingerprint audit: transparency log self-check failed: " +
			"The transparency log failed its self-check at tree size 4, so no checkpoint was signed. Check the log storage.",
	}, sent)
	assert.Equal(t, []string{
		fmt.Sprintf("log_key_problem/log/%d/1/{\"Problem\":\"mismatch\"}", clock),
		fmt.Sprintf("log_self_check_failed/log/%d/1/{\"Size\":4}", clock),
	}, adminNotices())
	f.now.Add(24 * 3600)
	t.Setenv(EnvLogSigningKey, "")
	_, err = SignCheckpoint(ctx)
	require.ErrorIs(t, err, ErrLogSignerMissing)
	assert.Equal(t, fmt.Sprintf(keyProblem, "missing"), sent[len(sent)-1])
	assert.Len(t, sent, 3)
	assert.Equal(t, fmt.Sprintf("log_key_problem/log/%d/2/{\"Problem\":\"missing\"}", clock+24*3600), adminNotices()[0])
	require.NoError(t, model.DB.Model(&model.FpLogHash{}).Where("storage_index = ?", top.StorageIndex).Update("hash", top.Hash).Error)
	d.NotifyRoot = nil
	Configure(d)
	logRootNotice = recorder
	f.now.Store(clock)
	t.Setenv(EnvAnchorKey, "not a key")
	_, err = LoadAnchorSigner()
	require.ErrorIs(t, err, ErrAnchorKeyMalformed)
	t.Setenv(EnvAnchorKey, f.anchor)
	latest, err := model.GetLatestFpCheckpoint()
	require.NoError(t, err)
	assert.Equal(t, int64(3), latest.TreeSize, "a refusal signs nothing")

	// A key file readable by others is reported once (its path, never its
	// content) and still used.
	dir := t.TempDir()
	readable := filepath.Join(dir, "readable.key")
	require.NoError(t, os.WriteFile(readable, []byte(f.key.skey+"\n"), 0o600))
	require.NoError(t, os.Chmod(readable, 0o644))
	t.Setenv(EnvLogSigningKey, "")
	t.Setenv(EnvLogSigningKeyFile, readable)
	result, err = SignCheckpoint(ctx)
	require.NoError(t, err)
	assert.Equal(t, [2]any{int64(4), true}, [2]any{result.TreeSize, result.Created})
	assert.Equal(t, 1, strings.Count(serverLog.String(), "readable by other users"))
	assert.Contains(t, serverLog.String(), "fingerprint key file "+readable+" is readable by other users")

	// A sealed key file opens with the data key and not with another.
	sealedKey, err := Seal([]byte(f.key.skey))
	require.NoError(t, err)
	sealedFile := filepath.Join(dir, "sealed.key")
	require.NoError(t, os.WriteFile(sealedFile, []byte(sealedKey), 0o600))
	t.Setenv(EnvLogSigningKeyFile, sealedFile)
	loaded, err := LoadLogSigner(false)
	require.NoError(t, err)
	assert.Equal(t, [2]string{f.key.vkey, logTestOrigin}, [2]string{loaded.VKey, loaded.Origin})
	t.Setenv(DataKeyEnv, strings.Repeat("cd", 32))
	_, err = LoadLogSigner(false)
	require.ErrorIs(t, err, ErrSealedDataUnreadable)
	t.Setenv(DataKeyEnv, testDataKey)

	// Rotation: the new key is added while the previous one still signs, so
	// the next checkpoint carries both signatures; the old key is retired
	// only once such a checkpoint exists.
	t.Setenv(EnvLogSigningKeyFile, "")
	t.Setenv(EnvLogSigningKey, key2.skey)
	_, err = ChangeLogKeys(ctx, LogKeysAddLogKey, LogKeyReasonScheduled)
	require.ErrorIs(t, err, errPreviousLogKeyMissing)
	_, err = ChangeLogKeys(ctx, "drop_everything", "")
	key, _ = fpMessageKey(t, err)
	assert.Equal(t, "Log key action {{action}} is not supported", key)
	t.Setenv(EnvLogPreviousSigningKey, f.key.skey)
	_, err = ChangeLogKeys(ctx, LogKeysRetireLogKey, "")
	require.ErrorIs(t, err, errLogKeyRotationUnverified)
	added, err := ChangeLogKeys(ctx, LogKeysAddLogKey, LogKeyReasonScheduled)
	require.NoError(t, err)
	assert.Equal(t, LogKeyChange{LogIndex: 4, Change: LogKeysAddLogKey, LogVerifierKeys: []string{f.key.vkey, key2.vkey},
		AnchorKeyIDs: []string{anchor1.KeyID}}, added)
	_, err = ChangeLogKeys(ctx, LogKeysAddLogKey, LogKeyReasonScheduled)
	require.ErrorIs(t, err, errLogKeyInUse)
	_, err = ChangeLogKeys(ctx, LogKeysRetireLogKey, "")
	require.ErrorIs(t, err, errLogKeyRotationUnverified, "no checkpoint covers the rotation yet")
	result, err = SignCheckpoint(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(5), result.TreeSize)
	latest, err = model.GetLatestFpCheckpoint()
	require.NoError(t, err)
	opened, err = note.Open([]byte(latest.SignedNote), note.VerifierList(verifier1, verifier2))
	require.NoError(t, err)
	assert.Len(t, opened.Sigs, 2, "the rotation checkpoint is signed by both keys")
	retired, err := ChangeLogKeys(ctx, LogKeysRetireLogKey, "")
	require.NoError(t, err)
	assert.Equal(t, []string{key2.vkey}, retired.LogVerifierKeys)
	t.Setenv(EnvLogPreviousSigningKey, "")
	result, err = SignCheckpoint(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(6), result.TreeSize)
	latest, err = model.GetLatestFpCheckpoint()
	require.NoError(t, err)
	opened, err = note.Open([]byte(latest.SignedNote), note.VerifierList(verifier2))
	require.NoError(t, err)
	assert.Len(t, opened.Sigs, 1)
	_, err = note.Open([]byte(latest.SignedNote), note.VerifierList(verifier1))
	assert.Error(t, err, "the retired key no longer signs")

	// A key that is not listed signs nothing.
	t.Setenv(EnvLogSigningKey, f.key.skey)
	appendTestAnnotation(t, "four")
	_, err = SignCheckpoint(ctx)
	require.ErrorIs(t, err, errLogSignerNotListed)
	assert.Equal(t, []string{"log_key_problem/log/map[Problem:no_signer]"}, f.takeNotices())
	t.Setenv(EnvLogSigningKey, key2.skey)

	// The anchor key changes only to another key.
	_, err = ChangeLogKeys(ctx, LogKeysSetAnchorKey, "")
	require.ErrorIs(t, err, errAnchorKeyInUse)
	t.Setenv(EnvAnchorKey, anchor2)
	newAnchor, err := LoadAnchorSigner()
	require.NoError(t, err)
	setAnchor, err := ChangeLogKeys(ctx, LogKeysSetAnchorKey, "")
	require.NoError(t, err)
	assert.Equal(t, []string{newAnchor.KeyID}, setAnchor.AnchorKeyIDs)
	entries := requireLogConsistent(t)
	genesis := logEntryBody[LogKeysBody](t, entries[0])
	for _, e := range entries[1:] {
		if e.Type != string(LogEntryKeys) {
			continue
		}
		body := logEntryBody[LogKeysBody](t, e)
		assert.Equal(t, [2]any{genesis.Rekor, genesis.OTSCalendars}, [2]any{body.Rekor, body.OTSCalendars}, "a key change keeps the anchoring targets")
		assert.Empty(t, body.LabelKeyCommitment)
	}

	// The public keys carry the ranges in which each key was listed.
	pub, err := GetLogPubKeys()
	require.NoError(t, err)
	assert.Equal(t, []LogKeyRange{{VKey: f.key.vkey, FromLogIndex: 0, ToLogIndex: retired.LogIndex}, {VKey: key2.vkey, FromLogIndex: added.LogIndex, ToLogIndex: -1}}, pub.LogKeys)
	require.Len(t, pub.AnchorKeys, 2)
	assert.Equal(t, [3]any{anchor1.KeyID, int64(0), setAnchor.LogIndex}, [3]any{pub.AnchorKeys[0].KeyID, pub.AnchorKeys[0].FromLogIndex, pub.AnchorKeys[0].ToLogIndex})
	assert.Equal(t, [3]any{newAnchor.KeyID, setAnchor.LogIndex, int64(-1)}, [3]any{pub.AnchorKeys[1].KeyID, pub.AnchorKeys[1].FromLogIndex, pub.AnchorKeys[1].ToLogIndex})
	block, _ := pem.Decode([]byte(pub.AnchorKeys[1].PublicKeyPEM))
	require.NotNil(t, block)
	assert.Equal(t, newAnchor.PublicDER, block.Bytes)
	_, root, err = LogTreeHead()
	require.NoError(t, err)
	status, err := GetLogStatus()
	require.NoError(t, err)
	assert.Equal(t, LogStatus{Initialized: true, Origin: logTestOrigin, TreeSize: 8, RootHash: hex.EncodeToString(root[:]), CheckpointSize: 6, CheckpointAt: logTestNow,
		Signer: LogKeyStatus{Configured: true, Key: key2.vkey, Listed: true}, AnchorKey: LogKeyStatus{Configured: true, Key: newAnchor.KeyID, Listed: true},
		LabelKeyReadable: true, ConfigurationError: map[string]*common.Message{}, Anchors: []LogAnchorGroup{}, Notices: []LogNoticeView{
			{Kind: NoticeLogKeyProblem, Subject: "log", LastSentAt: logTestNow + 86400, SentCount: 2, LastDetail: `{"Problem":"missing"}`},
			{Kind: NoticeLogSelfCheckFailed, Subject: "log", LastSentAt: logTestNow, SentCount: 1, LastDetail: `{"Size":4}`},
		}}, status, "the status lists the notices sent about the log, newest first")

	// Key problems appear in the status as translatable messages under the
	// key's name, never with the key file's path, which only the server log
	// names.
	missingKeyFile := filepath.Join(t.TempDir(), "missing.key")
	t.Setenv(EnvLogPreviousSigningKeyFile, missingKeyFile)
	t.Setenv(EnvAnchorKey, "not a key")
	status, err = GetLogStatus()
	require.NoError(t, err)
	assert.Equal(t, map[string]*common.Message{
		"previous_signer": common.NewMessage("The key file named by {{name}} cannot be read", map[string]any{"name": EnvLogPreviousSigningKeyFile}),
		"anchor_key":      ErrAnchorKeyMalformed,
	}, status.ConfigurationError)
	statusJSON, err := common.Marshal(status)
	require.NoError(t, err)
	assert.NotContains(t, string(statusJSON), missingKeyFile)
	assert.Contains(t, serverLog.String(), "fingerprint key file "+missingKeyFile+" cannot be read: ")
	t.Setenv(EnvLogPreviousSigningKeyFile, "")
	t.Setenv(EnvAnchorKey, anchor2)

	// No private key material reached the server log.
	logText := serverLog.String()
	for name, secret := range map[string]string{
		"key 1":         strings.SplitN(f.key.skey, "+", 5)[4],
		"key 2":         strings.SplitN(key2.skey, "+", 5)[4],
		"anchor 1":      strings.Split(f.anchor, "\n")[1],
		"anchor 2":      strings.Split(anchor2, "\n")[1],
		"sealed blob":   sealedPrefix,
		"private label": "PRIVATE",
	} {
		assert.NotContains(t, logText, secret, name)
	}

	// keygen writes new keys with private modes, never over existing files,
	// and prints only public values.
	t.Setenv("CRYPTO_SECRET", "")
	out := filepath.Join(t.TempDir(), "keys")
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, RunKeysCLI([]string{"keygen", "--origin", logTestOrigin, "--out", out}, &stdout, &stderr), stderr.String())
	files := map[string]os.FileMode{"log-signing.key": 0o600, "log-verifier.vkey": 0o644, "anchor-signing.pem": 0o600, "anchor-public.pem": 0o644}
	contents := map[string]string{}
	for name, mode := range files {
		info, err := os.Stat(filepath.Join(out, name))
		require.NoError(t, err)
		assert.Equal(t, mode, info.Mode().Perm(), name)
		content, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err)
		contents[name] = string(content)
	}
	t.Setenv(EnvLogSigningKey, "")
	t.Setenv(EnvLogSigningKeyFile, filepath.Join(out, "log-signing.key"))
	t.Setenv(EnvAnchorKey, "")
	t.Setenv(EnvAnchorKeyFile, filepath.Join(out, "anchor-signing.pem"))
	generated, err := LoadLogSigner(false)
	require.NoError(t, err)
	assert.Equal(t, [2]string{strings.TrimSpace(contents["log-verifier.vkey"]), logTestOrigin}, [2]string{generated.VKey, generated.Origin})
	generatedAnchor, err := LoadAnchorSigner()
	require.NoError(t, err)
	publicBlock, _ := pem.Decode([]byte(contents["anchor-public.pem"]))
	require.NotNil(t, publicBlock)
	assert.Equal(t, generatedAnchor.PublicDER, publicBlock.Bytes)
	assert.Equal(t, fmt.Sprintf("log verifier key: %s\nanchor key id: %s\n\n%s=%s\n%s=%s\n", generated.VKey, generatedAnchor.KeyID,
		EnvLogSigningKeyFile, filepath.Join(out, "log-signing.key"), EnvAnchorKeyFile, filepath.Join(out, "anchor-signing.pem")), stdout.String())
	skey := strings.TrimSpace(contents["log-signing.key"])
	for _, secret := range []string{strings.SplitN(skey, "+", 5)[4], strings.Split(contents["anchor-signing.pem"], "\n")[1], "PRIVATE"} {
		assert.NotContains(t, stdout.String()+stderr.String(), secret)
	}
	stdout.Reset()
	assert.Equal(t, 1, RunKeysCLI([]string{"keygen", "--origin", logTestOrigin, "--out", out}, &stdout, &stderr))
	assert.Contains(t, stderr.String(), "already exists")
	assert.Empty(t, stdout.String())
	for name, content := range contents {
		again, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err)
		assert.Equal(t, content, string(again), "%s is not overwritten", name)
	}

	// --seal seals the private files with the data key.
	sealedOut := filepath.Join(t.TempDir(), "sealed")
	stdout.Reset()
	require.Equal(t, 0, RunKeysCLI([]string{"keygen", "--origin", logTestOrigin, "--out", sealedOut, "--seal"}, &stdout, &stderr), stderr.String())
	for _, name := range []string{"log-signing.key", "anchor-signing.pem"} {
		content, err := os.ReadFile(filepath.Join(sealedOut, name))
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(string(content), sealedPrefix), name)
	}
	t.Setenv(EnvLogSigningKeyFile, filepath.Join(sealedOut, "log-signing.key"))
	t.Setenv(EnvAnchorKeyFile, filepath.Join(sealedOut, "anchor-signing.pem"))
	sealedSigner, err := LoadLogSigner(false)
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), sealedSigner.VKey)
	_, err = LoadAnchorSigner()
	require.NoError(t, err)

	// Usage errors exit 2, an invalid origin 1, and neither writes a file.
	unused := filepath.Join(t.TempDir(), "unused")
	for _, args := range [][]string{nil, {"rotate"}, {"keygen"}, {"keygen", "--origin", logTestOrigin}, {"keygen", "--out", unused},
		{"keygen", "--origin", logTestOrigin, "--out", unused, "extra"}, {"keygen", "--bogus"}} {
		assert.Equal(t, 2, RunKeysCLI(args, &stdout, &stderr), "%q", args)
	}
	assert.Equal(t, 1, RunKeysCLI([]string{"keygen", "--origin", "Example.com/log", "--out", unused}, &stdout, &stderr))
	_, err = os.Stat(unused)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestChannelLabelAndPublicNote checks the anonymous channel labels (the
// HMAC of the committed label key, stable across a reload, refused when
// the sealed key cannot be opened or does not match its commitment) and
// the public-note rule that keeps channel names and upstream addresses out
// of the log.
func TestChannelLabelAndPublicNote(t *testing.T) {
	useTestDatabase(t)
	useTestLog(t)
	ctx := context.Background()

	_, err := ChannelLabel(model.DB, 7)
	require.ErrorIs(t, err, ErrLogNotInitialized)
	_, err = InitLog(ctx)
	require.NoError(t, err)
	state, err := model.GetFpLogState(model.DB)
	require.NoError(t, err)
	labelKey, err := Open(state.LabelKeyEnc)
	require.NoError(t, err)
	require.Len(t, labelKey, 32)
	commitment := sha256.Sum256(append([]byte("fp-label-key/v1"), labelKey...))
	assert.Equal(t, hex.EncodeToString(commitment[:]), state.LabelKeyCommitment)
	mac := hmac.New(sha256.New, labelKey)
	mac.Write([]byte("fp-channel-label/v1\x007"))
	want := hex.EncodeToString(mac.Sum(nil))[:8]
	label, err := ChannelLabel(model.DB, 7)
	require.NoError(t, err)
	assert.Equal(t, want, label)
	labelKeyCache.Store(nil)
	label, err = ChannelLabel(model.DB, 7)
	require.NoError(t, err)
	assert.Equal(t, want, label, "stable across a reload")
	other, err := ChannelLabel(model.DB, 8)
	require.NoError(t, err)
	assert.NotEqual(t, label, other)

	// A label key that does not open, or opens to another key than the
	// committed one, stops the caller.
	labelKeyCache.Store(nil)
	t.Setenv(DataKeyEnv, strings.Repeat("cd", 32))
	_, err = ChannelLabel(model.DB, 7)
	require.ErrorIs(t, err, ErrSealedDataUnreadable)
	t.Setenv(DataKeyEnv, testDataKey)
	setLabelKey := func(column, value string) {
		require.NoError(t, model.DB.Model(&model.FpLogState{}).Where("id = ?", model.FpLogStateID).Update(column, value).Error)
	}
	setLabelKey("label_key_commitment", strings.Repeat("0", 64))
	_, err = ChannelLabel(model.DB, 7)
	require.ErrorIs(t, err, errLabelKeyMismatch)
	setLabelKey("label_key_commitment", state.LabelKeyCommitment)
	otherKey, err := Seal(bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	setLabelKey("label_key_enc", otherKey)
	_, err = ChannelLabel(model.DB, 7)
	require.ErrorIs(t, err, errLabelKeyMismatch)
	setLabelKey("label_key_enc", state.LabelKeyEnc)
	label, err = ChannelLabel(model.DB, 7)
	require.NoError(t, err)
	assert.Equal(t, want, label)

	// Public notes: 1 to 500 characters of plain text that name no channel
	// and no upstream host (of 4 or more characters; a base URL saved
	// without a scheme names its host too).
	for _, c := range []model.Channel{
		{Name: "Acme Relay East", Key: "test-key-1", BaseURL: new("https://relay.acme-upstream.test:8443/v1")},
		{Name: "abc", Key: "test-key-2", BaseURL: new("abc")},
		{Name: "  Zed Proxy  ", Key: "test-key-3", BaseURL: new("")},
		{Name: "Edge Node", Key: "test-key-4", BaseURL: new(" Api.Bare-Upstream.test:8080/v1 ")},
	} {
		require.NoError(t, model.DB.Create(&c).Error)
	}
	for _, c := range []struct {
		note string
		want error
	}{
		{"model-a answered as model-b on 2026-12-01", nil},
		{"first line\nsecond line", nil},
		{strings.Repeat("é", 500), nil},
		{"abc and xyz were fine", nil},
		{"", errPublicNoteInvalid},
		{" \n ", errPublicNoteInvalid},
		{strings.Repeat("é", 501), errPublicNoteInvalid},
		{"tab\tseparated", errPublicNoteInvalid},
		{"bell\a", errPublicNoteInvalid},
		{"bad \xff byte", errPublicNoteInvalid},
		{"see https://status.example.org", errPublicNoteLeaks},
		{"mirror at ftp://files", errPublicNoteLeaks},
		{"the ACME relay east channel failed", errPublicNoteLeaks},
		{"zed proxy timed out", errPublicNoteLeaks},
		{"Relay.Acme-Upstream.Test returned 502", errPublicNoteLeaks},
		{"api.bare-upstream.test was slow", errPublicNoteLeaks},
	} {
		err := ValidatePublicNote(c.note)
		if c.want == nil {
			assert.NoError(t, err, c.note)
		} else {
			assert.ErrorIs(t, err, c.want, c.note)
		}
	}

	// An annotation passes the same rule and needs an existing target.
	_, err = AppendAnnotation(ctx, 0, "see https://status.example.org")
	require.ErrorIs(t, err, errPublicNoteLeaks)
	_, err = AppendAnnotation(ctx, 1, "Genesis checked")
	key, params := fpMessageKey(t, err)
	assert.Equal(t, "Annotation target {{index}} does not exist", key)
	assert.Equal(t, map[string]any{"index": int64(1)}, params)
	annotation, err := AppendAnnotation(ctx, 0, "Genesis checked")
	require.NoError(t, err)
	entries := requireLogConsistent(t)
	require.Len(t, entries, 2)
	assert.Equal(t, [2]any{annotation.Index, "entry:0"}, [2]any{entries[1].LogIndex, entries[1].Subject})
	assert.Equal(t, AnnotationBody{TargetLogIndex: 0, Note: "Genesis checked", At: logTestNow}, logEntryBody[AnnotationBody](t, entries[1]))
}

// TestJCSVectors runs CanonicalJSON over the RFC 8785 vectors that the
// offline verifier checks too.
func TestJCSVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "cmd", "fpverify", "testdata", "jcs_vectors.json"))
	require.NoError(t, err)
	var vectors struct {
		Valid []struct {
			Name      string `json:"name"`
			Input     string `json:"input"`
			Canonical string `json:"canonical"`
		} `json:"valid"`
		Invalid []struct {
			Name  string `json:"name"`
			Input string `json:"input"`
		} `json:"invalid"`
	}
	require.NoError(t, common.Unmarshal(data, &vectors))
	require.NotEmpty(t, vectors.Valid)
	require.NotEmpty(t, vectors.Invalid)
	for _, v := range vectors.Valid {
		got, err := CanonicalJSON(common.RawMessage(v.Input))
		require.NoError(t, err, v.Name)
		assert.Equal(t, v.Canonical, string(got), v.Name)
	}
	for _, v := range vectors.Invalid {
		_, err := CanonicalJSON(common.RawMessage(v.Input))
		assert.Error(t, err, v.Name)
	}
}

// ---------------------------------------------------------------------------
// Batch lifecycle
// ---------------------------------------------------------------------------

// TestBatchLifecycle walks probe batches through commit, activation,
// retirement and reveal. A draft is committed under the active, logged
// baseline that lists it (a derived baseline commits its parent's KBF
// drafts) with the method's limits; drafts of an unlogged baseline, an
// unlisted or broken draft, an unreviewed LINEUP draft, a LINEUP draft of a
// model without an active audit baseline and a discarded draft are not. A
// batch is activated only once a confirmed Rekor anchor covers its commit,
// at most batch_active_per_layer per model, layer and listing baseline. It
// retires by uses or by days, and is revealed after the reveal delay once no
// run that may still be logged cites it, with its plaintext and, for FC, the
// reference counts of the listing baseline of its commit. A second run
// changes nothing; with audits disabled retirement and reveal still run and
// nothing is committed. Use reservations never pass the committed or the
// method's max uses, also under concurrency.
func TestBatchLifecycle(t *testing.T) {
	useTestDatabase(t)
	f := useTestLog(t)
	ctx := context.Background()
	setFingerprintOptions(t, map[string]string{"batch_max_uses": "3", "batch_max_days": "5", "reveal_delay_days": "2", "batch_active_per_layer": "2"})
	const day = int64(24 * 60 * 60)

	t.Run("use reservation", func(t *testing.T) {
		useTestDatabase(t)
		_, err := ActivateMethod(CurrentMethodDefinition(nil), logTestNow)
		require.NoError(t, err)
		cases := []struct {
			batch model.FpProbeBatch
			want  int64
		}{
			{model.FpProbeBatch{BatchId: "kbf_committed", Status: model.FpBatchStatusActive, MaxUses: 2}, 2},
			{model.FpProbeBatch{BatchId: "kbf_fallback", Status: model.FpBatchStatusActive}, 3},
			{model.FpProbeBatch{BatchId: "kbf_retired", Status: model.FpBatchStatusRetired, MaxUses: 2}, 0},
		}
		for _, c := range cases {
			c.batch.Layer, c.batch.ModelKey = LayerKBF, "model-a"
			require.NoError(t, model.CreateFpProbeBatch(model.DB, &c.batch))
			var granted atomic.Int64
			var wg sync.WaitGroup
			for range 6 {
				wg.Go(func() {
					assert.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
						ok, err := IncrementFpProbeBatchUses(tx, c.batch.BatchId)
						if ok {
							granted.Add(1)
						}
						return err
					}))
				})
			}
			wg.Wait()
			assert.Equal(t, c.want, granted.Load(), c.batch.BatchId)
			stored, err := model.GetFpProbeBatchByBatchID(c.batch.BatchId)
			require.NoError(t, err)
			assert.Equal(t, int(c.want), stored.Uses, c.batch.BatchId)
		}
	})

	method, err := ActivateMethod(CurrentMethodDefinition(nil), logTestNow-1000)
	require.NoError(t, err)
	// newBatch stores a draft of the layer for modelKey under the method,
	// built and sealed like a registration's. LINEUP and disguise items are
	// opaque here: items, or one short session.
	newBatch := func(layer, modelKey, methodVersion string, baselineID, reviewedAt int64, items ...common.RawMessage) (*model.FpProbeBatch, BatchContent) {
		var row *model.FpProbeBatch
		var content BatchContent
		switch layer {
		case LayerKBF:
			row, content, err = BuildBatch(modelKey, methodVersion, kbfTestItems(t, 3))
		case LayerFC:
			row, content, err = BuildBatch(modelKey, methodVersion, []probe.FCQuestion{
				{ID: NewProbeItemID(), Prompt: "Pick a weekday. One word only.", Categories: []string{"monday", "friday"}, Separate: 1},
				{ID: NewProbeItemID(), Prompt: "Pick a colour. One word only.", Categories: []string{"red", "blue"}, Separate: 1},
			})
		default:
			if len(items) == 0 {
				items = []common.RawMessage{common.RawMessage(`{"id":"s1","turns":[{"user":"Say hello.","assistant":""}]}`)}
			}
			content = BatchContent{BatchID: layer + "_" + randomHex(10), Layer: layer, ModelKey: modelKey, Nonce: randomHex(32), MethodVersion: methodVersion,
				Items: items}
			var root, sealed string
			root, err = BatchRoot(content)
			require.NoError(t, err)
			sealed, err = Seal([]byte(testJSON(t, content)))
			row = &model.FpProbeBatch{BatchId: content.BatchID, Layer: layer, ModelKey: modelKey, ItemCount: len(items), MerkleRoot: root,
				Status: model.FpBatchStatusDraft, Content: model.LongText(sealed), ContentEncrypted: true,
				CommitLogIndex: model.FpLogIndexNone, RevealLogIndex: model.FpLogIndexNone}
		}
		require.NoError(t, err)
		row.BaselineId, row.ReviewedAt = baselineID, reviewedAt
		require.NoError(t, model.CreateFpProbeBatch(model.DB, row))
		return row, content
	}
	newBaseline := func(modelKey, sourceType, status string, data map[string]any) *model.FpBaseline {
		b := &model.FpBaseline{ModelKey: modelKey, SourceType: sourceType, MethodVersion: method.Version, CapturedAt: logTestNow - 500,
			Status: status, Data: model.LongText(testJSON(t, data)), LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpBaseline(model.DB, b))
		return b
	}

	// Baseline "old" made the KBF drafts and FC drafts that a rebuild
	// replaces; "derived" lists the old KBF drafts and new FC drafts.
	old := newBaseline("model-a", SourceTypeOfficial, model.FpBaselineStatusSuperseded, testBaselineData(t, "model-a"))
	kbf1, kbf1Content := newBatch(LayerKBF, "model-a", method.Version, old.Id, 0)
	kbf2, _ := newBatch(LayerKBF, "model-a", method.Version, old.Id, 0)
	kbf3, _ := newBatch(LayerKBF, "model-a", method.Version, old.Id, 0)
	fcOld, _ := newBatch(LayerFC, "model-a", method.Version, old.Id, 0)

	// The rebuild discards the old FC drafts only.
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		discarded, err := DiscardDraftBatches(tx, old.Id, LayerFC)
		assert.Equal(t, 1, discarded)
		return err
	}))
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		discarded, err := DiscardDraftBatches(tx, old.Id, LayerFC)
		assert.Zero(t, discarded)
		return err
	}))
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		_, err := DiscardDraftBatches(tx, 0, LayerFC)
		assert.Error(t, err)
		return nil
	}))

	data := testBaselineData(t, "model-a")
	derived := newBaseline("model-a", SourceTypeOfficial, model.FpBaselineStatusActive, data)
	fc1, fc1Content := newBatch(LayerFC, "model-a", method.Version, derived.Id, 0)
	// fc2 names old as its maker, but only derived lists it and has counts
	// for its questions: its commit and its reveal's reference go by derived.
	fc2, fc2Content := newBatch(LayerFC, "model-a", method.Version, old.Id, 0)
	kbfV9, _ := newBatch(LayerKBF, "model-a", "v9", old.Id, 0)
	kbfBroken, _ := newBatch(LayerKBF, "model-a", method.Version, old.Id, 0)
	require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("id = ?", kbfBroken.Id).Update("item_count", 2).Error)
	newBatch(LayerKBF, "model-a", method.Version, old.Id, 0) // listed by no baseline
	fc1Questions, err := fc1Content.FCQuestions()
	require.NoError(t, err)
	fc2Questions, err := fc2Content.FCQuestions()
	require.NoError(t, err)
	data["kbf"].(map[string]any)["batch_ids"] = []string{kbf1.BatchId, kbf2.BatchId, kbf3.BatchId, kbfV9.BatchId, kbfBroken.BatchId}
	data["fc"].(map[string]any)["batch_ids"] = []string{fc1.BatchId, fc2.BatchId}
	data["fc"].(map[string]any)["counts"] = map[string][]int{
		fc1Questions[0].ID: {3, 1, 0}, fc1Questions[1].ID: {2, 2, 1}, fc2Questions[0].ID: {4, 0, 0}, "q-other": {1, 1, 1},
	}
	require.NoError(t, model.UpdateFpBaseline(derived.Id, map[string]any{"data": testJSON(t, data)}))

	// Model-d's official baseline is stale, so its audits use none even
	// though an OpenRouter baseline is active; model-c has no baseline.
	newBaseline("model-d", SourceTypeOfficial, model.FpBaselineStatusStale, testBaselineData(t, "model-d"))
	newBaseline("model-d", SourceTypeOpenRouter, model.FpBaselineStatusActive, testBaselineData(t, "model-d"))
	lineupUnreviewed, _ := newBatch(LayerLineup, "model-a", method.Version, 0, 0)
	newBatch(LayerLineup, "model-c", method.Version, 0, logTestNow-60)
	newBatch(LayerLineup, "model-d", method.Version, 0, logTestNow-60)
	// The plaintext of a batch is revealed in one entry. lineupA's
	// batch_reveal entry fits MaxLogEntryBytes; lineupTooLarge's content
	// does too, but its entry does not, so it is never committed.
	lineupItem := func(userBytes int) common.RawMessage {
		return common.RawMessage(testJSON(t, map[string]any{"id": "s1", "turns": []map[string]string{{"user": strings.Repeat("x", userBytes), "assistant": ""}}}))
	}
	lineupA, _ := newBatch(LayerLineup, "model-a", method.Version, 0, logTestNow-60, lineupItem(MaxLogEntryBytes-1024))
	lineupTooLarge, lineupTooLargeContent := newBatch(LayerLineup, "model-a", method.Version, 0, logTestNow-60, lineupItem(MaxLogEntryBytes-400))
	tooLargePlain, err := CanonicalJSON(lineupTooLargeContent)
	require.NoError(t, err)
	require.Less(t, len(tooLargePlain), MaxLogEntryBytes)
	newBatch(LayerDisguise, "", method.Version, 0, 0)

	// Nothing happens before genesis.
	_, err = RunBatchLifecycle(ctx, logTestNow)
	require.ErrorIs(t, err, ErrLogNotInitialized)
	_, err = InitLog(ctx)
	require.NoError(t, err)
	// Model-b's baseline became active without being logged.
	modelB := testBaselineData(t, "model-b")
	modelBBaseline := newBaseline("model-b", SourceTypeOfficial, model.FpBaselineStatusActive, modelB)
	kbfB, _ := newBatch(LayerKBF, "model-b", method.Version, modelBBaseline.Id, 0)
	modelB["kbf"].(map[string]any)["batch_ids"] = []string{kbfB.BatchId}
	require.NoError(t, model.UpdateFpBaseline(modelBBaseline.Id, map[string]any{"data": testJSON(t, modelB)}))

	batch := func(row *model.FpProbeBatch) *model.FpProbeBatch {
		stored, err := model.GetFpProbeBatchByBatchID(row.BatchId)
		require.NoError(t, err)
		return stored
	}
	statuses := func(rows ...*model.FpProbeBatch) []string {
		var got []string
		for _, row := range rows {
			got = append(got, batch(row).Status)
		}
		return got
	}
	run := func(now int64) LifecycleSummary {
		f.now.Store(now)
		summary, err := RunBatchLifecycle(ctx, now)
		require.NoError(t, err)
		return summary
	}
	moved := func(s LifecycleSummary) [5]int {
		return [5]int{s.Committed, s.Activated, s.Retired, s.Revealed, s.BlockedReveals}
	}

	// Commit. The broken draft fails alone; the others go on.
	t1 := logTestNow + 10
	f.now.Store(t1)
	summary, err := RunBatchLifecycle(ctx, t1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), kbfBroken.BatchId)
	assert.Equal(t, [5]int{6, 0, 0, 0, 0}, moved(summary), "no activation before a Rekor anchor")
	assert.Equal(t, map[string]int{
		CommitReasonNotListed: 1, CommitReasonBaselineNotLogged: 1, CommitReasonMethodNotLogged: 1,
		CommitReasonNotReviewed: 1, CommitReasonNoAuditBaseline: 2, CommitReasonLayerPending: 1, CommitReasonTooLarge: 1,
	}, summary.NotEligible)
	discarded, err := model.DiscardFpDraftBatch(model.DB, kbfBroken.BatchId)
	require.NoError(t, err)
	require.True(t, discarded)
	derived, err = model.GetFpBaseline(derived.Id)
	require.NoError(t, err)
	require.GreaterOrEqual(t, derived.LogIndex, int64(0))
	committed := batch(kbf1)
	assert.Equal(t, [5]int64{t1, 3, 5, 2, 0}, [5]int64{committed.CommittedAt, int64(committed.MaxUses), int64(committed.MaxDays), int64(committed.RevealDelayDays), committed.ActivatedAt})
	entry, err := model.GetFpLogEntry(committed.CommitLogIndex)
	require.NoError(t, err)
	assert.Equal(t, [3]string{"batch_commit", "batch:" + kbf1.BatchId, "model-a"}, [3]string{entry.Type, entry.Subject, entry.ModelKey})
	assert.Equal(t, BatchCommitBody{
		BatchID: kbf1.BatchId, Layer: LayerKBF, Model: "model-a", BaselineID: derived.Id, BaselineLogIndex: derived.LogIndex,
		MethodVersion: method.Version, ItemCount: 3, MerkleRoot: kbf1.MerkleRoot,
		Leaf: "RFC 8785 canonical JSON of {batch_id, nonce, item}", Tree: "RFC 6962 SHA-256 Merkle tree over the leaves in item order",
		MaxUses: 3, MaxDays: 5, RevealDelayDays: 2,
	}, logEntryBody[BatchCommitBody](t, *entry), "the listing baseline, not the one that made the batch")
	lineupCommit, err := model.GetFpLogEntry(batch(lineupA).CommitLogIndex)
	require.NoError(t, err)
	assert.Equal(t, derived.Id, logEntryBody[BatchCommitBody](t, *lineupCommit).BaselineID, "a LINEUP batch is listed by the model's audit baseline")
	assert.Equal(t, []string{model.FpBatchStatusDiscarded, model.FpBatchStatusDraft, model.FpBatchStatusDraft, model.FpBatchStatusDraft,
		model.FpBatchStatusDraft}, statuses(fcOld, kbfV9, kbfB, lineupUnreviewed, lineupTooLarge))
	requireLogConsistent(t)

	// Activation waits for a confirmed Rekor anchor of a checkpoint that
	// covers the commit: lineupA's commit is the last entry, so an anchor of
	// a tree of that size does not cover it. At most two batches of a model,
	// layer and listing baseline are active.
	lastCommit := batch(lineupA).CommitLogIndex
	for _, anchor := range []model.FpAnchor{
		{CheckpointSize: lastCommit, Kind: model.FpAnchorKindRekor, Target: "https://rekor.example.test", Status: model.FpAnchorStatusConfirmed},
		{CheckpointSize: lastCommit + 5, Kind: model.FpAnchorKindRekor, Target: "https://rekor.example.test", Status: model.FpAnchorStatusPending},
		{CheckpointSize: lastCommit + 5, Kind: model.FpAnchorKindOTS, Target: "https://ots.example.test", Status: model.FpAnchorStatusConfirmed},
	} {
		created, err := model.CreateFpAnchor(&anchor)
		require.NoError(t, err)
		require.True(t, created)
	}
	t2 := logTestNow + 20
	assert.Equal(t, [5]int{0, 4, 0, 0, 0}, moved(run(t2)))
	assert.Equal(t, []string{model.FpBatchStatusActive, model.FpBatchStatusActive, model.FpBatchStatusCommitted, model.FpBatchStatusActive,
		model.FpBatchStatusActive, model.FpBatchStatusCommitted}, statuses(kbf1, kbf2, kbf3, fc1, fc2, lineupA))
	assert.Equal(t, t2, batch(kbf1).ActivatedAt)
	created, err := model.CreateFpAnchor(&model.FpAnchor{CheckpointSize: lastCommit + 1, Kind: model.FpAnchorKindRekor,
		Target: "https://rekor.example.test", Status: model.FpAnchorStatusConfirmed})
	require.NoError(t, err)
	require.True(t, created)
	t3 := logTestNow + 30
	assert.Equal(t, [5]int{0, 1, 0, 0, 0}, moved(run(t3)))
	assert.Equal(t, []string{model.FpBatchStatusCommitted, model.FpBatchStatusActive}, statuses(kbf3, lineupA))

	// Retire by uses; the same run gives the freed place to the next
	// committed batch.
	var uses []bool
	for range 4 {
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			ok, err := IncrementFpProbeBatchUses(tx, kbf1.BatchId)
			uses = append(uses, ok)
			return err
		}))
	}
	assert.Equal(t, []bool{true, true, true, false}, uses, "the committed max uses")
	t4 := logTestNow + 40
	assert.Equal(t, [5]int{0, 1, 1, 0, 0}, moved(run(t4)))
	assert.Equal(t, []string{model.FpBatchStatusRetired, model.FpBatchStatusActive}, statuses(kbf1, kbf3))
	assert.Equal(t, t4, batch(kbf3).ActivatedAt)

	// Reveal waits for the delay, then for every run that cites the batch
	// and may still be logged. Lab runs, finished runs that sent nothing and
	// logged runs never block it.
	assert.Equal(t, [5]int{}, moved(run(t4+2*day-1)))
	citing := `["` + kbf1.BatchId + `"]`
	for _, r := range []model.FpRun{
		{Kind: model.FpRunKindE2E, NetworkPolicy: model.FpNetworkPolicyLab, Status: model.FpRunStatusSucceeded, ProbesSent: 3},
		{Kind: model.FpRunKindE2E, NetworkPolicy: model.FpNetworkPolicyPublic, Status: model.FpRunStatusCancelled},
		{Kind: model.FpRunKindDrift, NetworkPolicy: model.FpNetworkPolicyPublic, Status: model.FpRunStatusSucceeded, ProbesSent: 2, LogIndex: 1},
	} {
		r.ModelKey, r.BatchIds = "model-a", model.LongText(citing)
		if r.LogIndex == 0 {
			r.LogIndex = model.FpLogIndexNone
		}
		require.NoError(t, model.CreateFpRun(&r))
	}
	t7 := t4 + 2*day
	for _, blocker := range []model.FpRun{
		{Kind: model.FpRunKindE2E, Status: model.FpRunStatusSucceeded, ProbesSent: 3},
		{Kind: model.FpRunKindChannel, Status: model.FpRunStatusFailed, ProbesSent: 1},
		{Kind: model.FpRunKindDrift, Status: model.FpRunStatusSucceeded, ProbesSent: 2},
		{Kind: model.FpRunKindConfirm, Status: model.FpRunStatusRunning},
	} {
		blocker.ModelKey, blocker.NetworkPolicy, blocker.BatchIds, blocker.LogIndex = "model-a", model.FpNetworkPolicyPublic, model.LongText(citing), model.FpLogIndexNone
		require.NoError(t, model.CreateFpRun(&blocker))
		assert.Equal(t, [5]int{0, 0, 0, 0, 1}, moved(run(t7)), "a %s %s run blocks the reveal", blocker.Status, blocker.Kind)
		if blocker.Status == model.FpRunStatusRunning {
			require.NoError(t, model.UpdateFpRun(blocker.Id, map[string]any{"status": model.FpRunStatusCancelled}))
		} else {
			require.NoError(t, model.SetFpLogIndex(model.DB, &model.FpRun{}, blocker.Id, 1))
		}
	}
	assert.Equal(t, [5]int{0, 0, 0, 1, 0}, moved(run(t7)))
	revealedKBF := batch(kbf1)
	assert.Equal(t, model.FpBatchStatusRevealed, revealedKBF.Status)
	assert.False(t, revealedKBF.ContentEncrypted)
	assert.Equal(t, t7, revealedKBF.RevealedAt)
	// The plaintext is the canonical JSON of the content, which still
	// matches the committed root.
	canonical, err := CanonicalJSON(kbf1Content)
	require.NoError(t, err)
	assert.Equal(t, string(canonical), string(revealedKBF.Content))
	opened, err := OpenBatch(revealedKBF)
	require.NoError(t, err)
	assert.Equal(t, kbf1Content.Nonce, opened.Nonce)
	entry, err = model.GetFpLogEntry(revealedKBF.RevealLogIndex)
	require.NoError(t, err)
	assert.Equal(t, [2]string{"batch_reveal", "batch:" + kbf1.BatchId}, [2]string{entry.Type, entry.Subject})
	reveal := logEntryBody[BatchRevealBody](t, *entry)
	assert.Equal(t, string(canonical), string(reveal.Content))
	reveal.Content = nil
	assert.Equal(t, BatchRevealBody{BatchID: kbf1.BatchId, CommitLogIndex: revealedKBF.CommitLogIndex, MerkleRoot: kbf1.MerkleRoot,
		ActivatedAt: t2, RetiredAt: t4, Uses: 3}, reveal)

	// Retirement by days and the reveals that follow run with audits
	// disabled, which commit nothing, not even an eligible draft. An FC
	// reveal takes its reference counts from the listing baseline of its
	// commit, superseded by then.
	setFingerprintOptions(t, map[string]string{"enabled": "false"})
	t8 := t4 + 5*day // kbf3's last day ends; the others' ended earlier
	lineupLate, _ := newBatch(LayerLineup, "model-a", method.Version, 0, t8-60)
	lateRow := batch(lineupLate)
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		listing, ok, reason, err := CommitEligible(tx, lateRow)
		require.NotNil(t, listing)
		assert.Equal(t, [3]any{derived.Id, true, ""}, [3]any{listing.Id, ok, reason})
		return err
	}))
	summary = run(t8)
	assert.Equal(t, [5]int{0, 0, 5, 0, 0}, moved(summary))
	assert.Empty(t, summary.NotEligible)
	assert.Equal(t, model.FpBatchStatusDraft, batch(lineupLate).Status)
	require.NoError(t, model.UpdateFpBaseline(derived.Id, map[string]any{"status": model.FpBaselineStatusSuperseded}))
	// An active method that does not load stops no reveal either: the
	// failure is returned and the committed limits apply.
	require.NoError(t, model.DB.Model(&model.FpMethodVersion{}).Where("id = ?", method.Id).Update("suite_hash", strings.Repeat("0", 64)).Error)
	t9 := t8 + 2*day
	f.now.Store(t9)
	summary, err = RunBatchLifecycle(ctx, t9)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match its suite hash")
	assert.Equal(t, [5]int{0, 0, 0, 5, 0}, moved(summary))
	require.NoError(t, model.DB.Model(&model.FpMethodVersion{}).Where("id = ?", method.Id).Update("suite_hash", method.SuiteHash).Error)
	assert.Equal(t, slices.Repeat([]string{model.FpBatchStatusRevealed}, 5), statuses(kbf2, kbf3, fc1, fc2, lineupA))
	for _, c := range []struct {
		row  *model.FpProbeBatch
		want map[string][]int
	}{
		{fc1, map[string][]int{fc1Questions[0].ID: {3, 1, 0}, fc1Questions[1].ID: {2, 2, 1}}},
		{fc2, map[string][]int{fc2Questions[0].ID: {4, 0, 0}}},
	} {
		entry, err = model.GetFpLogEntry(batch(c.row).RevealLogIndex)
		require.NoError(t, err)
		assert.JSONEq(t, testJSON(t, c.want), string(logEntryBody[BatchRevealBody](t, *entry).Reference), c.row.BatchId)
	}

	// A second run changes nothing.
	setFingerprintOptions(t, map[string]string{"enabled": "true"})
	size, _, err := LogTreeHead()
	require.NoError(t, err)
	assert.Equal(t, [5]int{}, moved(run(t9)))
	again, _, err := LogTreeHead()
	require.NoError(t, err)
	assert.Equal(t, size, again)
	entries := requireLogConsistent(t)
	types := map[string]int{}
	for _, e := range entries {
		types[e.Type]++
	}
	assert.Equal(t, [2]int{6, 6}, [2]int{types["batch_commit"], types["batch_reveal"]})
}

// ---------------------------------------------------------------------------
// Phase 2: the shared wire layer, the end-to-end executor and audit accounts
// ---------------------------------------------------------------------------

// testTokenKey is the audit token key of the end-to-end tests: synthetic,
// 48 characters like the keys common.GenerateKey makes.
const testTokenKey = "AuditKey0123456789abcdefghijklmnopqrstuvwxyzABCD"

// testClientProfile sets no Accept header, so the executor's own choice
// shows, and an anthropic-version that the executor must override.
var testClientProfile = ClientProfile{ID: "test-cli", Headers: map[string][]HeaderField{
	"*":                       {{Name: "User-Agent", Value: "test-cli/1.0"}, {Name: "X-Test-Client", Value: "yes"}},
	string(ProtocolAnthropic): {{Name: "User-Agent", Value: "test-cli/1.0"}, {Name: "anthropic-version", Value: "2099-01-01"}},
}}

// TestClientRequestAndReadResponse checks the wire layer the relayed
// executors share: the request each protocol's SDK would send (fixed paths,
// official field names, no affinity or identity fields), parsing by status
// and content type, the kept headers, the usage_missing rule, the answer
// validity reasons, the charge of a call, the protocol choice and the
// built-in client profiles.
func TestClientRequestAndReadResponse(t *testing.T) {
	hi := []ProbeMessage{{Role: RoleUser, Content: "Hi"}}
	high := ParamsProfile{ReasoningEffort: "high"}
	affinityFields := []string{"provider", "user", "metadata", "prompt_cache_key", "safety_identifier"}
	requests := []struct {
		protocol Protocol
		model    string
		stream   bool
		path     string
		fields   map[string]any
	}{
		{ProtocolOpenAIChat, "model-a", false, "/v1/chat/completions", map[string]any{"model": "model-a", "max_completion_tokens": float64(64), "reasoning_effort": "high"}},
		{ProtocolOpenAIChat, "vendor/model-a", true, "/v1/chat/completions", map[string]any{"model": "vendor/model-a", "stream": true, "stream_options": map[string]any{"include_usage": true}}},
		{ProtocolOpenAIResponses, "model-a", false, "/v1/responses", map[string]any{"model": "model-a", "max_output_tokens": float64(64), "reasoning": map[string]any{"effort": "high"}}},
		{ProtocolOpenAIResponses, "model-a", true, "/v1/responses", map[string]any{"stream": true}},
		{ProtocolAnthropic, "model-a", false, "/v1/messages", map[string]any{"model": "model-a", "max_tokens": float64(64), "output_config": map[string]any{"effort": "high"}}},
		{ProtocolAnthropic, "model-a", true, "/v1/messages", map[string]any{"stream": true}},
		{ProtocolGemini, "models/model-a.1", false, "/v1beta/models/model-a.1:generateContent", map[string]any{
			"generationConfig": map[string]any{"maxOutputTokens": float64(64), "thinkingConfig": map[string]any{"thinkingLevel": "high"}},
		}},
		{ProtocolGemini, "model-a", true, "/v1beta/models/model-a:streamGenerateContent?alt=sse", nil},
	}
	for _, c := range requests {
		t.Run(fmt.Sprintf("request %s stream=%v", c.protocol, c.stream), func(t *testing.T) {
			call, err := ClientRequest(ProbeRequest{Protocol: c.protocol, Model: c.model, Messages: hi, MaxTokens: 64, Params: high, Stream: c.stream})
			require.NoError(t, err)
			assert.Equal(t, c.path, call.Path)
			assert.Equal(t, c.stream, call.Stream)
			var body map[string]any
			require.NoError(t, common.Unmarshal(call.Body, &body))
			for name, want := range c.fields {
				assert.Equal(t, want, body[name], name)
			}
			for _, name := range affinityFields {
				assert.NotContains(t, body, name)
			}
			_, streamField := body["stream"]
			assert.Equal(t, c.stream && c.protocol != ProtocolGemini, streamField, "Gemini streams by path")
		})
	}
	for _, req := range []ProbeRequest{
		{Protocol: "bogus", Model: "model-a", Messages: hi},
		{Protocol: ProtocolOpenAIChat, Model: "model-a"},
		{Protocol: ProtocolOpenAIChat, Model: "model a", Messages: hi},
		{Protocol: ProtocolGemini, Model: "model/../a", Messages: hi},
		{Protocol: ProtocolGemini, Model: "models/model a", Messages: hi},
	} {
		_, err := ClientRequest(req)
		require.Error(t, err, "%s %q", req.Protocol, req.Model)
	}
	_, err := ClientRequest(ProbeRequest{Protocol: ProtocolGemini, Model: "model?alt=json", Messages: hi})
	key, _ := fpMessageKey(t, err)
	assert.Equal(t, "Model name {{model}} is invalid", key, "a Gemini model name is one path segment")

	chatStream := sseBody(
		`data: {"choices":[{"delta":{"content":"Hel"}}]}`,
		`: PING`,
		`data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":2}}`,
		`data: [DONE]`,
	)
	anthropicJSON := `{"type":"message","role":"assistant","content":[{"type":"text","text":"46"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":1}}`
	// Start lies one second back, so TTFT and Latency have a known floor.
	start := time.Now().Add(-time.Second)
	responses := []struct {
		name     string
		meta     ResponseMeta
		body     string
		wantErr  error
		check    func(t *testing.T, out ProbeResponse)
		readable bool
	}{
		{
			name: "json answer",
			meta: ResponseMeta{Protocol: ProtocolOpenAIChat, Status: 200, Header: http.Header{"Content-Type": {"application/json"}, "X-Oneapi-Request-Id": {"req-1"}}},
			body: fixtureOpenAIChat,
			check: func(t *testing.T, out ProbeResponse) {
				assert.Equal(t, "Hi! How can I help?", out.Text)
				assert.Equal(t, FinishStop, out.FinishReason)
				assert.Equal(t, []any{7, 20, 0, 4}, usageValues(out.Usage))
				assert.Equal(t, "req-1", out.Headers["x-oneapi-request-id"])
				assert.Zero(t, out.TTFT, "TTFT exists only for streams")
			},
		},
		{
			name: "event stream",
			meta: ResponseMeta{Protocol: ProtocolOpenAIChat, Stream: true, Status: 200, Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}},
			body: chatStream,
			check: func(t *testing.T, out ProbeResponse) {
				assert.Equal(t, "Hello", out.Text)
				assert.Equal(t, []any{9, 2, nil, nil}, usageValues(out.Usage))
				assert.Len(t, out.SSEEvents, 4, "a comment line is not an event")
				assert.GreaterOrEqual(t, out.TTFT, time.Second)
				assert.GreaterOrEqual(t, out.Latency, out.TTFT)
			},
		},
		{
			name: "stream refused with a JSON error",
			meta: ResponseMeta{Protocol: ProtocolOpenAIChat, Stream: true, Status: 429, Header: http.Header{"Content-Type": {"application/json"}}},
			body: `{"error":{"message":"slow down","type":"rate_limit","code":"rate_limit_exceeded"}}`,
			check: func(t *testing.T, out ProbeResponse) {
				require.NotNil(t, out.Error)
				assert.Equal(t, "rate_limit_exceeded", out.Error.Code)
				assert.Empty(t, out.SSEEvents)
			},
		},
		{
			name: "stream answered with a JSON body",
			meta: ResponseMeta{Protocol: ProtocolAnthropic, Stream: true, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}},
			body: anthropicJSON,
			check: func(t *testing.T, out ProbeResponse) {
				assert.Equal(t, "46", out.Text)
				assert.Equal(t, []any{5, 1, nil, nil}, usageValues(out.Usage))
			},
		},
		{
			name:    "event stream to a non-streamed request",
			meta:    ResponseMeta{Protocol: ProtocolOpenAIChat, Status: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}},
			body:    chatStream,
			wantErr: ErrMalformedResponse,
		},
		{
			name:    "body over the size limit",
			meta:    ResponseMeta{Protocol: ProtocolGemini, Status: 200, Header: http.Header{"Content-Type": {"application/json"}}},
			body:    `{"candidates":[{"content":{"parts":[{"text":"` + strings.Repeat("x", MaxResponseBody) + `"}]}}]}`,
			wantErr: ErrResponseTooLarge,
			check: func(t *testing.T, out ProbeResponse) {
				assert.True(t, out.Truncated)
				assert.Len(t, out.Body, MaxResponseBody)
			},
		},
	}
	for _, c := range responses {
		t.Run("response "+c.name, func(t *testing.T) {
			c.meta.Start = start
			out, err := ReadResponse(strings.NewReader(c.body), c.meta)
			if c.wantErr != nil {
				require.ErrorIs(t, err, c.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, c.meta.Status, out.Status)
			assert.True(t, out.RequestSent)
			assert.GreaterOrEqual(t, out.Latency, time.Second)
			if c.check != nil {
				c.check(t, out)
			}
		})
	}

	kept := KeepHeaders(http.Header{
		"X-Oneapi-Request-Id": {"20261208-abc"},
		"X-Upstream-Trace-Id": {"trace-1"},
		"Set-Cookie":          {"session=1"},
		"Content-Type":        {"application/json"},
	})
	assert.Equal(t, map[string]string{"x-oneapi-request-id": "20261208-abc", "x-upstream-trace-id": "trace-1"}, kept)

	n := func(v int) *int { return &v }
	usageCases := []struct {
		name    string
		usage   ProbeUsage
		text    string
		stream  bool
		cleared bool
	}{
		{"non-stream 0/0 with text", ProbeUsage{Input: n(0), Output: n(0)}, "46", false, true},
		{"non-stream 0/0 without text", ProbeUsage{Input: n(0), Output: n(0)}, "", false, true},
		{"non-stream 0/0 with zero cache and reasoning", ProbeUsage{Input: n(0), Output: n(0), Cached: n(0), Reasoning: n(0)}, "46", false, true},
		{"stream 0/0 with text", ProbeUsage{Input: n(0), Output: n(0)}, "46", true, true},
		{"stream 0/0 with empty text", ProbeUsage{Input: n(0), Output: n(0)}, "  ", true, false},
		{"cache-only usage", ProbeUsage{Input: n(0), Output: n(0), Cached: n(100)}, "46", false, false},
		{"no usage", ProbeUsage{}, "46", false, false},
		{"input only", ProbeUsage{Input: n(0)}, "46", false, false},
		{"real counts", ProbeUsage{Input: n(5), Output: n(1)}, "46", false, false},
	}
	for _, c := range usageCases {
		out := ProbeResponse{Usage: c.usage, Text: c.text}
		assert.Equal(t, c.cleared, NormalizeRelayedUsage(&out, c.stream), c.name)
		assert.Equal(t, c.cleared, out.UsageZeroed, c.name)
		if c.cleared {
			assert.Equal(t, ProbeUsage{}, out.Usage, c.name)
		} else {
			assert.Equal(t, c.usage, out.Usage, c.name)
		}
	}

	answer := ProbeResponse{Status: 200, Text: " 46 ", FinishReason: FinishStop}
	with := func(edit func(*ProbeResponse)) ProbeResponse {
		r := answer
		edit(&r)
		return r
	}
	answerCases := []struct {
		resp    ProbeResponse
		err     error
		text    string
		invalid string
	}{
		{answer, nil, "46", ""},
		{answer, errors.New("cut"), "", AnswerInvalidError},
		{with(func(r *ProbeResponse) { r.Status = 503 }), nil, "", AnswerInvalidStatus},
		{with(func(r *ProbeResponse) { r.Error = &UpstreamError{Status: 200, Type: "server_error"} }), nil, "", AnswerInvalidError},
		{with(func(r *ProbeResponse) { r.FinishReason = FinishLength }), nil, "", AnswerInvalidFinishLength},
		{with(func(r *ProbeResponse) { r.FinishReason = FinishContentFilter }), nil, "", AnswerInvalidFinishContentFilter},
		{with(func(r *ProbeResponse) { r.FinishReason = FinishError }), nil, "", AnswerInvalidFinishError},
		{with(func(r *ProbeResponse) { r.FinishReason = FinishToolCalls }), nil, "", AnswerInvalidFinishToolCalls},
		{with(func(r *ProbeResponse) { r.Text = " \n " }), nil, "", AnswerInvalidEmpty},
		{with(func(r *ProbeResponse) { r.Text, r.FinishReason = "", "" }), nil, "", AnswerInvalidEmpty},
	}
	for i, c := range answerCases {
		text, invalid := AnswerText(c.resp, c.err)
		assert.Equal(t, c.text, text, i)
		assert.Equal(t, c.invalid, invalid, i)
	}

	// The worst case of this request: 100/2 + 16 + 64 = 130 input tokens and
	// the 50-token output limit.
	chargeReq := ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: []ProbeMessage{{Role: RoleUser, Content: strings.Repeat("x", 100)}}, MaxTokens: 50}
	price := Price{InPerM: 2, OutPerM: 10, Basis: PriceBasisReferenceList}
	chargeCases := []struct {
		name      string
		resp      ProbeResponse
		err       error
		in, out   int64
		estimated bool
	}{
		{"reported usage", ProbeResponse{Status: 200, Text: "46", Usage: ProbeUsage{Input: n(7), Output: n(20)}}, nil, 7, 20, false},
		{"input only", ProbeResponse{Status: 200, Text: "46", Usage: ProbeUsage{Input: n(7)}}, nil, 7, 0, false},
		{"0/0 next to text, as a reference reports it", ProbeResponse{Status: 200, Text: "46", Usage: ProbeUsage{Input: n(0), Output: n(0)}}, nil, 130, 50, true},
		{"0/0 next to an empty stream answer", ProbeResponse{Status: 200, Usage: ProbeUsage{Input: n(0), Output: n(0)}}, nil, 0, 0, false},
		{"usage zeroed by the relay rule", ProbeResponse{Status: 200, Text: "46", UsageZeroed: true}, nil, 130, 50, true},
		{"server error without usage", ProbeResponse{Status: 502}, nil, 130, 50, true},
		{"rejection without usage", ProbeResponse{Status: 400}, nil, 0, 0, false},
		{"written, answer lost", ProbeResponse{RequestSent: true}, errors.New("connection reset"), 130, 50, true},
		{"cancelled", ProbeResponse{}, context.Canceled, 130, 50, true},
		{"deadline", ProbeResponse{}, fmt.Errorf("fingerprint: send request: %w", context.DeadlineExceeded), 130, 50, true},
		{"never left", ProbeResponse{}, errors.New("dial refused"), 0, 0, false},
	}
	for _, c := range chargeCases {
		charge := ChargeOf(chargeReq, c.resp, c.err, price)
		assert.Equal(t, c.in, charge.InputTokens, c.name)
		assert.Equal(t, c.out, charge.OutputTokens, c.name)
		assert.Equal(t, c.estimated, charge.Estimated, c.name)
		assert.InDelta(t, (float64(c.in)*2+float64(c.out)*10)/1e6, charge.USD, 1e-15, c.name)
		assert.Equal(t, PriceBasisReferenceList, charge.PriceBasis, c.name)
	}

	baseline := BaselineData{Protocol: ProtocolAnthropic}
	assert.Equal(t, ProtocolAnthropic, AuditProtocol(baseline, ""))
	assert.Equal(t, ProtocolOpenAIChat, AuditProtocol(baseline, ProtocolOpenAIChat))
	assert.Equal(t, ProtocolAnthropic, AuditProtocol(baseline, "bogus"), "an unknown override falls back to the baseline")

	defaults := ClientProfiles(nil)
	assert.Equal(t, defaults, ClientProfiles(&operation_setting.FingerprintSetting{}))
	ids := make([]string, 0, len(defaults))
	for _, profile := range defaults {
		ids = append(ids, profile.ID)
		require.NoError(t, validateClientProfile(profile), profile.ID)
		for _, protocol := range publicProtocols {
			assert.True(t, slices.ContainsFunc(profile.headersFor(protocol), func(h HeaderField) bool {
				return strings.EqualFold(h.Name, "User-Agent") && h.Value != ""
			}), "%s %s", profile.ID, protocol)
		}
	}
	assert.Equal(t, []string{"python-sdk", "node-sdk", "plain-http"}, ids)
	custom := &operation_setting.FingerprintSetting{E2EClientProfiles: `[{"id":"one","headers":{"*":[{"name":"User-Agent","value":"one/1"}]}}]`}
	assert.Equal(t, []ClientProfile{{ID: "one", Headers: map[string][]HeaderField{"*": {{Name: "User-Agent", Value: "one/1"}}}}}, ClientProfiles(custom))
	custom.E2EClientProfiles = `[{"id":"chat-only","headers":{"openai_chat":[{"name":"User-Agent","value":"c/1"}]}},` +
		`{"id":"two","headers":{"*":[{"name":"User-Agent","value":"two/1"}]}}]`
	assert.Equal(t, []ClientProfile{{ID: "two", Headers: map[string][]HeaderField{"*": {{Name: "User-Agent", Value: "two/1"}}}}}, ClientProfiles(custom),
		"a profile that leaves a protocol without headers is not used")
	custom.E2EClientProfiles = `[{"id":"chat-only","headers":{"openai_chat":[{"name":"User-Agent","value":"c/1"}]}}]`
	assert.Equal(t, defaults, ClientProfiles(custom))
	r := rand.New(rand.NewPCG(1, 2))
	drawn := map[string]int{}
	for range 300 {
		drawn[SelectClientProfile(defaults, r).ID]++
	}
	for _, id := range ids {
		assert.Positive(t, drawn[id], id)
	}
	assert.Equal(t, ClientProfile{}, SelectClientProfile(nil, r))
	profileRefusals := []struct {
		profile ClientProfile
		key     string
	}{
		{ClientProfile{ID: "partial", Headers: map[string][]HeaderField{string(ProtocolOpenAIChat): {{Name: "User-Agent", Value: "x/1"}}}}, "Client profile {{id}} must set a User-Agent header"},
		{ClientProfile{ID: "creds", Headers: map[string][]HeaderField{"*": {{Name: "User-Agent", Value: "x/1"}, {Name: "Authorization", Value: "Bearer x"}}}}, "Client profile {{id}} sets header {{header}}, which is not allowed"},
		{ClientProfile{ID: "Bad ID", Headers: map[string][]HeaderField{"*": {{Name: "User-Agent", Value: "x/1"}}}}, "Setting {{key}} must be a JSON list of client profiles"},
	}
	for _, c := range profileRefusals {
		key, _ := fpMessageKey(t, validateClientProfile(c.profile))
		assert.Equal(t, c.key, key, c.profile.ID)
	}
}

// TestE2ETargetResolution checks where end-to-end audits go: the lab origin
// before the setting, the private-resolution flag, and a refusal instead of
// any fallback.
func TestE2ETargetResolution(t *testing.T) {
	const base = "https://API.Example.com/"
	cases := []struct {
		name    string
		setting *operation_setting.FingerprintSetting
		deps    Deps
		want    E2ETarget
		key     string
	}{
		{"public", &operation_setting.FingerprintSetting{E2EBaseURL: base}, Deps{}, E2ETarget{Origin: "https://api.example.com", Policy: OriginPolicyPublic}, ""},
		{"private resolution", &operation_setting.FingerprintSetting{E2EBaseURL: base, E2EAllowPrivateResolution: true}, Deps{}, E2ETarget{Origin: "https://api.example.com", Policy: OriginPolicyPrivateResolution}, ""},
		{"lab beats the setting", &operation_setting.FingerprintSetting{E2EBaseURL: base, E2EAllowPrivateResolution: true}, Deps{E2ELabOrigin: "http://127.0.0.1:3000/"}, E2ETarget{Origin: "http://127.0.0.1:3000", Policy: OriginPolicyLab}, ""},
		{"lab without a setting", nil, Deps{E2ELabOrigin: "https://lab.test:8443"}, E2ETarget{Origin: "https://lab.test:8443", Policy: OriginPolicyLab}, ""},
		{"empty", &operation_setting.FingerprintSetting{}, Deps{}, E2ETarget{}, "The public API base URL of end-to-end audits is not configured"},
		{"no setting", nil, Deps{}, E2ETarget{}, "The public API base URL of end-to-end audits is not configured"},
		{"invalid stored value", &operation_setting.FingerprintSetting{E2EBaseURL: "http://api.example.com"}, Deps{}, E2ETarget{}, "The public API base URL of end-to-end audits is not configured"},
		{"invalid lab origin", &operation_setting.FingerprintSetting{E2EBaseURL: base}, Deps{E2ELabOrigin: "http://127.0.0.1:3000/v1"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin with credentials", nil, Deps{E2ELabOrigin: "http://user:secret@127.0.0.1:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin over ftp", nil, Deps{E2ELabOrigin: "ftp://127.0.0.1:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at cloud metadata", &operation_setting.FingerprintSetting{E2EBaseURL: base}, Deps{E2ELabOrigin: "http://169.254.169.254"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at the unspecified address", nil, Deps{E2ELabOrigin: "http://0.0.0.0:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin in 0.0.0.0/8", nil, Deps{E2ELabOrigin: "http://0.1.2.3:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at IPv4 multicast", nil, Deps{E2ELabOrigin: "http://224.0.0.1:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at IPv6 multicast", nil, Deps{E2ELabOrigin: "http://[ff02::1]:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at IPv6 link-local with a zone", nil, Deps{E2ELabOrigin: "http://[fe80::1%25eth0]:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at IPv4-mapped cloud metadata", nil, Deps{E2ELabOrigin: "http://[::ffff:169.254.169.254]:3000"}, E2ETarget{}, "End-to-end audits are not configured"},
		{"lab origin at an IPv6 loopback", nil, Deps{E2ELabOrigin: "http://[::1]:3000"}, E2ETarget{Origin: "http://[::1]:3000", Policy: OriginPolicyLab}, ""},
		{"lab origin at a private IPv4", nil, Deps{E2ELabOrigin: "http://10.0.0.7:3000"}, E2ETarget{Origin: "http://10.0.0.7:3000", Policy: OriginPolicyLab}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ResolveE2ETarget(c.setting, c.deps)
			if c.deps.E2ELabOrigin != "" {
				// The startup validator accepts exactly the lab origins that
				// ResolveE2ETarget accepts.
				assert.Equal(t, c.key == "", ValidateE2ELabOrigin(c.deps.E2ELabOrigin) == nil)
			}
			if c.key != "" {
				key, _ := fpMessageKey(t, err)
				assert.Equal(t, c.key, key)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
	assert.Equal(t, "api.example.com", E2ETarget{Origin: "https://api.example.com"}.Host())
	assert.Equal(t, "127.0.0.1", E2ETarget{Origin: "http://127.0.0.1:3000"}.Host())
}

// e2eSite stands in for new-api's public API: it records each request (its
// body read before the handler runs) and answers with handler.
type e2eSite struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
}

func newE2ESite(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body []byte)) *e2eSite {
	t.Helper()
	site := &e2eSite{}
	site.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		site.mu.Lock()
		site.requests = append(site.requests, r.Clone(context.Background()))
		site.bodies = append(site.bodies, body)
		site.mu.Unlock()
		handler(w, r, body)
	}))
	t.Cleanup(site.Close)
	return site
}

// last is the last request the site received and its body.
func (s *e2eSite) last(t *testing.T) (*http.Request, map[string]any) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.requests)
	var body map[string]any
	if raw := s.bodies[len(s.bodies)-1]; len(raw) > 0 {
		require.NoError(t, common.Unmarshal(raw, &body))
	}
	return s.requests[len(s.requests)-1], body
}

func (s *e2eSite) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// answer writes a fixed response.
func answer(status int, contentType string, headers map[string]string, body string) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// e2eTestConfig is a valid lab configuration for origin.
func e2eTestConfig(origin string, profile ClientProfile) E2EConfig {
	return E2EConfig{Target: E2ETarget{Origin: origin, Policy: OriginPolicyLab}, TokenKey: testTokenKey, Profile: profile}
}

// newTestE2EExecutor is an executor that sends to site through its client.
func newTestE2EExecutor(t *testing.T, site *e2eSite, profile ClientProfile) *EndToEndExecutor {
	t.Helper()
	e, err := NewEndToEndExecutor(e2eTestConfig(site.URL, profile), site.Client())
	require.NoError(t, err)
	t.Cleanup(e.Close)
	return e
}

// e2eRoundTripFunc is an http.RoundTripper made of a function.
type e2eRoundTripFunc func(*http.Request) (*http.Response, error)

func (f e2eRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestEndToEndExecutor sends through a stand-in site: the credential header
// each protocol's SDK uses with the "sk-" prefix and never the URL, the
// client profile's headers instead of Go's, the relayed usage rule, a 3xx
// returned unfollowed, the key redacted wherever the site echoes it, every
// failure class, the model list, the size cap, and the origin of TTFT and
// latency, ordered with gates instead of sleeps.
func TestEndToEndExecutor(t *testing.T) {
	hi := []ProbeMessage{{Role: RoleUser, Content: "Hi"}}
	requestID := map[string]string{"X-Oneapi-Request-Id": "req-e2e-1"}
	protocols := []struct {
		protocol      Protocol
		path          string
		answer        string
		text          string
		usage         []any
		zeroed        bool
		credential    string
		credentialVal string
	}{
		{ProtocolOpenAIChat, "/v1/chat/completions", fixtureOpenAIChat, "Hi! How can I help?", []any{7, 20, 0, 4}, false, "Authorization", "Bearer sk-" + testTokenKey},
		{ProtocolOpenAIResponses, "/v1/responses",
			`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"46"}]}],"usage":{"input_tokens":5,"output_tokens":1}}`,
			"46", []any{5, 1, nil, nil}, false, "Authorization", "Bearer sk-" + testTokenKey},
		// new-api answers an Anthropic upstream that omitted usage with 0/0.
		{ProtocolAnthropic, "/v1/messages",
			`{"type":"message","role":"assistant","content":[{"type":"text","text":"46"}],"stop_reason":"end_turn","usage":{"input_tokens":0,"output_tokens":0}}`,
			"46", []any{nil, nil, nil, nil}, true, "X-Api-Key", "sk-" + testTokenKey},
		{ProtocolGemini, "/v1beta/models/model-a:generateContent",
			`{"candidates":[{"content":{"parts":[{"text":"46"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":1}}`,
			"46", []any{5, 1, 0, 0}, false, "X-Goog-Api-Key", "sk-" + testTokenKey},
	}
	credentialHeaders := []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"}
	for _, c := range protocols {
		t.Run(string(c.protocol), func(t *testing.T) {
			site := newE2ESite(t, answer(200, "application/json", requestID, c.answer))
			out, err := newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(),
				ProbeRequest{Protocol: c.protocol, Model: "model-a", Messages: hi, MaxTokens: 16})
			require.NoError(t, err)
			r, body := site.last(t)
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Equal(t, c.path, r.URL.Path)
			assert.NotContains(t, r.RequestURI, testTokenKey, "the key never goes in the URL")
			assert.Empty(t, r.URL.Query().Get("key"))
			for _, name := range credentialHeaders {
				if name == c.credential {
					assert.Equal(t, c.credentialVal, r.Header.Get(name))
				} else {
					assert.Empty(t, r.Header.Get(name), name)
				}
			}
			assert.Equal(t, "test-cli/1.0", r.Header.Get("User-Agent"))
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			assert.Equal(t, "application/json", r.Header.Get("Accept"))
			if c.protocol == ProtocolAnthropic {
				assert.Equal(t, "2023-06-01", r.Header.Get("anthropic-version"), "the pinned version overrides the profile's")
				assert.Empty(t, r.Header.Get("X-Test-Client"), "a protocol's own list replaces the * list")
			} else {
				assert.Equal(t, "yes", r.Header.Get("X-Test-Client"))
			}
			if c.protocol != ProtocolGemini {
				assert.Equal(t, "model-a", body["model"])
			}
			assert.Equal(t, 200, out.Status)
			assert.Equal(t, c.text, out.Text)
			assert.Equal(t, c.usage, usageValues(out.Usage))
			assert.Equal(t, c.zeroed, out.UsageZeroed)
			assert.True(t, out.RequestSent)
			assert.Equal(t, "req-e2e-1", out.Headers["x-oneapi-request-id"])
			assert.Equal(t, FailureNone, ClassifyE2EFailure(out, err))
		})
	}

	// A stream with a profile that sets Accept: the profile's value is sent,
	// and a 0/0 next to a streamed answer is cleared too.
	python := ClientProfiles(nil)[0]
	site := newE2ESite(t, answer(200, "text/event-stream", nil, sseBody(
		`data: {"choices":[{"delta":{"content":"Hel"}}]}`,
		`data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`,
		`data: [DONE]`,
	)))
	out, err := newTestE2EExecutor(t, site, python).Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi, Stream: true})
	require.NoError(t, err)
	r, body := site.last(t)
	assert.Equal(t, "OpenAI/Python 3.66.0", r.Header.Get("User-Agent"))
	assert.Equal(t, "python", r.Header.Get("X-Stainless-Lang"))
	assert.Equal(t, "application/json", r.Header.Get("Accept"))
	assert.Equal(t, true, body["stream"])
	assert.Equal(t, "Hello", out.Text)
	assert.True(t, out.UsageZeroed)
	assert.Equal(t, ProbeUsage{}, out.Usage)

	// Without an Accept in the profile, a stream asks for an event stream.
	site = newE2ESite(t, answer(200, "text/event-stream", nil, sseBody(`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `data: [DONE]`)))
	_, err = newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi, Stream: true})
	require.NoError(t, err)
	r, _ = site.last(t)
	assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))

	// A redirect is returned as is, never followed.
	site = newE2ESite(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	out, err = newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi})
	require.NoError(t, err)
	assert.Equal(t, http.StatusFound, out.Status)
	assert.Equal(t, 1, site.count(), "the redirect target is never requested")
	assert.Equal(t, FailureRedirect, ClassifyE2EFailure(out, err))

	// The key comes back as *** wherever the site echoes it.
	echoed := "sk-" + testTokenKey
	site = newE2ESite(t, answer(401, "application/json", map[string]string{"X-Oneapi-Request-Id": "req-" + echoed},
		`{"error":{"message":"invalid token `+echoed+`","type":"new_api_error","code":"`+echoed+`"}}`))
	out, err = newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi})
	require.NoError(t, err)
	require.NotNil(t, out.Error)
	assert.Equal(t, "invalid token sk-***", out.Error.Message)
	assert.Equal(t, "sk-***", out.Error.Code)
	assert.Equal(t, "req-sk-***", out.Headers["x-oneapi-request-id"])
	assert.NotContains(t, string(out.Body), testTokenKey)
	assert.Equal(t, FailureUnauthorized, ClassifyE2EFailure(out, err))
	site = newE2ESite(t, answer(200, "text/event-stream", nil, sseBody(
		`data: {"choices":[{"delta":{"content":"your key is `+echoed+`"},"finish_reason":"stop"}]}`, `data: [DONE]`)))
	out, err = newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi, Stream: true})
	require.NoError(t, err)
	assert.Equal(t, "your key is sk-***", out.Text)
	for _, event := range out.SSEEvents {
		assert.NotContains(t, event.Data, testTokenKey)
	}
	_, err = newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(), ProbeRequest{Protocol: ProtocolGemini, Model: "bad model " + testTokenKey, Messages: hi})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testTokenKey)
	key, params := fpMessageKey(t, err)
	assert.Equal(t, "Model name {{model}} is invalid", key)
	assert.Equal(t, map[string]any{"model": "bad model ***"}, params)

	e := newTestE2EExecutor(t, site, testClientProfile)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, value := range []any{e, *e, e.cfg} {
			text := fmt.Sprintf(verb, value)
			assert.NotContains(t, text, testTokenKey, verb)
			assert.Contains(t, text, "test-cli", verb)
			assert.Contains(t, text, site.URL, verb)
		}
	}
	encoded, err := common.Marshal(e.cfg)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), testTokenKey)

	// A refusal of the network policy, before anything was written.
	refused := &http.Client{Transport: e2eRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("%w: %s is not the origin", common.ErrFetchTargetRefused, r.URL.Host)
	})}
	refusedExecutor, err := NewEndToEndExecutor(e2eTestConfig("https://api.example.com", testClientProfile), refused)
	require.NoError(t, err)
	out, err = refusedExecutor.Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi})
	require.Error(t, err)
	assert.False(t, out.RequestSent)
	assert.Equal(t, FailureNetworkRefused, ClassifyE2EFailure(out, err))
	_, class, err := refusedExecutor.ListModels(context.Background())
	require.Error(t, err)
	assert.Equal(t, FailureNetworkRefused, class)

	// The size cap.
	site = newE2ESite(t, answer(200, "application/json", nil, `{"choices":[{"message":{"content":"`+strings.Repeat("x", MaxResponseBody)+`"}}]}`))
	out, err = newTestE2EExecutor(t, site, testClientProfile).Do(context.Background(), ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi})
	require.ErrorIs(t, err, ErrResponseTooLarge)
	assert.True(t, out.Truncated)
	assert.Equal(t, FailureIncomplete, ClassifyE2EFailure(out, err))

	upstream := func(status int, code, typ string) ProbeResponse {
		return ProbeResponse{Status: status, Error: &UpstreamError{Status: status, Code: code, Type: typ}}
	}
	refusal := fmt.Errorf("fingerprint: send request: %w", &url.Error{Op: "Post", URL: "https://api.example.com/v1/chat/completions",
		Err: fmt.Errorf("%w: address 10.0.0.5 is private", common.ErrFetchTargetRefused)})
	classes := []struct {
		name string
		resp ProbeResponse
		err  error
		want FailureClass
	}{
		{"answer", ProbeResponse{Status: 200, Text: "46"}, nil, FailureNone},
		{"network refused", ProbeResponse{}, refusal, FailureNetworkRefused},
		{"redirect", ProbeResponse{Status: 307}, nil, FailureRedirect},
		{"unauthorized", upstream(401, "", "new_api_error"), nil, FailureUnauthorized},
		{"unfunded by code", upstream(403, "insufficient_user_quota", "new_api_error"), nil, FailureUnfunded},
		{"unfunded by type", upstream(403, "", "insufficient_user_quota"), nil, FailureUnfunded},
		{"forbidden", upstream(403, "access_denied", ""), nil, FailureForbidden},
		{"forbidden without a body", ProbeResponse{Status: 403}, nil, FailureForbidden},
		{"no channel for the model", upstream(503, "model_not_found", "new_api_error"), nil, FailureModelUnavailable},
		{"model not found by type", upstream(404, "", "model_not_found"), nil, FailureModelUnavailable},
		{"rate limited", upstream(429, "rate_limit_exceeded", ""), nil, FailureRateLimited},
		{"server error", upstream(500, "", "server_error"), nil, FailureUpstream},
		{"other rejection", upstream(400, "invalid_request", ""), nil, FailureUpstream},
		{"error in a 2xx answer", upstream(200, "", "server_error"), nil, FailureUpstream},
		{"incomplete", ProbeResponse{Status: 200}, ErrIncompleteResponse, FailureIncomplete},
		{"malformed", ProbeResponse{Status: 200}, ErrMalformedResponse, FailureIncomplete},
		{"too large", ProbeResponse{Status: 200}, ErrResponseTooLarge, FailureIncomplete},
		{"redacted incomplete", ProbeResponse{Status: 200}, NewRedactor(testTokenKey).Error(fmt.Errorf("cut at %s: %w", testTokenKey, ErrIncompleteResponse)), FailureIncomplete},
		{"status before a read error", ProbeResponse{Status: 401}, errors.New("connection reset"), FailureUnauthorized},
		{"deadline", ProbeResponse{}, fmt.Errorf("fingerprint: send request: %w", context.DeadlineExceeded), FailureTransport},
		{"reset", ProbeResponse{RequestSent: true}, errors.New("connection reset"), FailureTransport},
	}
	for _, c := range classes {
		assert.Equal(t, c.want, ClassifyE2EFailure(c.resp, c.err), c.name)
	}

	// The model list, the health check at the start of a run.
	listCases := []struct {
		name   string
		handle func(http.ResponseWriter, *http.Request, []byte)
		models []string
		class  FailureClass
	}{
		{"list", answer(200, "application/json", nil, `{"object":"list","data":[{"id":"model-a","object":"model"},{"id":"model-b"}],"success":true}`), []string{"model-a", "model-b"}, FailureNone},
		{"empty list", answer(200, "application/json", nil, `{"object":"list","data":[]}`), []string{}, FailureNone},
		{"unauthorized", answer(401, "application/json", nil, `{"error":{"message":"invalid token `+echoed+`","type":"new_api_error"}}`), nil, FailureUnauthorized},
		{"unfunded", answer(403, "application/json", nil, `{"error":{"message":"quota","type":"new_api_error","code":"insufficient_user_quota"}}`), nil, FailureUnfunded},
		{"redirect", func(w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Redirect(w, r, "/login", http.StatusFound)
		}, nil, FailureRedirect},
		{"server error", answer(502, "text/html", nil, `<html>bad gateway</html>`), nil, FailureUpstream},
		{"malformed", answer(200, "application/json", nil, `{"data":`), nil, FailureIncomplete},
		{"not a list", answer(200, "application/json", nil, `{"object":"list"}`), nil, FailureIncomplete},
		{"too large", answer(200, "application/json", nil, `{"data":[{"id":"`+strings.Repeat("m", MaxResponseBody)+`"}]}`), nil, FailureIncomplete},
	}
	for _, c := range listCases {
		t.Run("list models "+c.name, func(t *testing.T) {
			site := newE2ESite(t, c.handle)
			models, class, err := newTestE2EExecutor(t, site, testClientProfile).ListModels(context.Background())
			assert.Equal(t, c.class, class)
			assert.Equal(t, c.models, models)
			if c.class == FailureNone {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), testTokenKey)
			}
			r, _ := site.last(t)
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/v1/models", r.URL.Path)
			assert.Equal(t, "Bearer sk-"+testTokenKey, r.Header.Get("Authorization"), "Bearer lists models in the OpenAI format")
			assert.Empty(t, r.Header.Get("X-Api-Key"))
			assert.Equal(t, "test-cli/1.0", r.Header.Get("User-Agent"))
			assert.Equal(t, "application/json", r.Header.Get("Accept"))
		})
	}

	// TTFT and latency run from the moment the request was written, which
	// comes after the dial the test releases and before the answer the test
	// releases. Only orderings are asserted.
	dialGate, release := make(chan struct{}), make(chan struct{})
	wroteAt := make(chan time.Time, 1)
	site = newE2ESite(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		<-release
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"Hel"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, sseBody(`data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}]}`, `data: [DONE]`))
	})
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		select {
		case <-dialGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, addr)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	gated, err := NewEndToEndExecutor(e2eTestConfig(site.URL, testClientProfile), &http.Client{Transport: transport})
	require.NoError(t, err)
	gated.onWrote = func(at time.Time) { wroteAt <- at }
	type result struct {
		out ProbeResponse
		err error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	go func() {
		out, err := gated.Do(ctx, ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: hi, Stream: true})
		done <- result{out, err}
	}()
	dialReleased := time.Now()
	close(dialGate)
	var wrote time.Time
	select {
	case wrote = <-wroteAt:
	case res := <-done:
		require.FailNow(t, "the request ended before it was written", "%v", res.err)
	}
	released := time.Now()
	close(release)
	res := <-done
	require.NoError(t, res.err)
	assert.Equal(t, "Hello", res.out.Text)
	assert.False(t, wrote.Before(dialReleased), "written after the dial")
	assert.False(t, released.Before(wrote))
	assert.GreaterOrEqual(t, res.out.TTFT, released.Sub(wrote), "TTFT starts when the request was written")
	assert.GreaterOrEqual(t, res.out.Latency, res.out.TTFT)

	valid := e2eTestConfig("https://api.example.com", testClientProfile)
	valid.Target.Policy = OriginPolicyPublic
	configCases := []struct {
		name   string
		edit   func(*E2EConfig)
		client *http.Client
		key    string
		ok     bool
	}{
		{"public", func(*E2EConfig) {}, http.DefaultClient, "", true},
		{"private resolution", func(c *E2EConfig) { c.Target.Policy = OriginPolicyPrivateResolution }, http.DefaultClient, "", true},
		{"lab IP literal", func(c *E2EConfig) { c.Target = E2ETarget{Origin: "https://127.0.0.1:8443", Policy: OriginPolicyLab} }, http.DefaultClient, "", true},
		{"public over http", func(c *E2EConfig) { c.Target.Origin = "http://api.example.com" }, http.DefaultClient, "", false},
		{"public IP literal", func(c *E2EConfig) { c.Target.Origin = "https://10.0.0.5" }, http.DefaultClient, "", false},
		{"public other port", func(c *E2EConfig) { c.Target.Origin = "https://api.example.com:8443" }, http.DefaultClient, "", false},
		{"not normalized", func(c *E2EConfig) { c.Target.Origin = "https://api.example.com/" }, http.DefaultClient, "", false},
		{"private with a path", func(c *E2EConfig) {
			c.Target = E2ETarget{Origin: "https://api.example.com/v1", Policy: OriginPolicyPrivateResolution}
		}, http.DefaultClient, "", false},
		{"lab with a path", func(c *E2EConfig) { c.Target = E2ETarget{Origin: "http://127.0.0.1:3000/v1", Policy: OriginPolicyLab} }, http.DefaultClient, "", false},
		{"lab with credentials", func(c *E2EConfig) { c.Target = E2ETarget{Origin: "http://u:p@127.0.0.1:3000", Policy: OriginPolicyLab} }, http.DefaultClient, "", false},
		{"lab other scheme", func(c *E2EConfig) { c.Target = E2ETarget{Origin: "ftp://127.0.0.1", Policy: OriginPolicyLab} }, http.DefaultClient, "", false},
		{"unknown policy", func(c *E2EConfig) { c.Target.Policy = "open" }, http.DefaultClient, "", false},
		{"short key", func(c *E2EConfig) { c.TokenKey = "Abc1234" }, http.DefaultClient, "", false},
		{"key with a space", func(c *E2EConfig) { c.TokenKey = "Abc 12345678" }, http.DefaultClient, "", false},
		{"long key", func(c *E2EConfig) { c.TokenKey = strings.Repeat("k", maxTokenKeyLen+1) }, http.DefaultClient, "", false},
		{"non-ASCII key", func(c *E2EConfig) { c.TokenKey = "Abc12345678é" }, http.DefaultClient, "", false},
		{"profile missing a protocol", func(c *E2EConfig) {
			c.Profile = ClientProfile{ID: "chat-only", Headers: map[string][]HeaderField{string(ProtocolOpenAIChat): {{Name: "User-Agent", Value: "x/1"}}}}
		}, http.DefaultClient, "Client profile {{id}} must set a User-Agent header", false},
		{"profile with a credential header", func(c *E2EConfig) {
			c.Profile = ClientProfile{ID: "creds", Headers: map[string][]HeaderField{"*": {{Name: "User-Agent", Value: "x/1"}, {Name: "X-Api-Key", Value: "k"}}}}
		}, http.DefaultClient, "Client profile {{id}} sets header {{header}}, which is not allowed", false},
		{"no client", func(*E2EConfig) {}, nil, "", false},
	}
	for _, c := range configCases {
		cfg := valid
		c.edit(&cfg)
		_, err := NewEndToEndExecutor(cfg, c.client)
		if c.ok {
			assert.NoError(t, err, c.name)
			continue
		}
		require.Error(t, err, c.name)
		if c.key != "" {
			key, _ := fpMessageKey(t, err)
			assert.Equal(t, c.key, key, c.name)
		}
	}
}

// lockedLogBuffer collects server log lines; common.SysLog writes under a
// read lock, so writes may come from several goroutines at once.
type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureServerLogs sends gin's default writers (the server log) to one
// buffer until the test ends.
func captureServerLogs(t *testing.T) *lockedLogBuffer {
	t.Helper()
	logs := &lockedLogBuffer{}
	common.LogWriterMu.Lock()
	previousOut, previousErr := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = logs, logs
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultWriter, gin.DefaultErrorWriter = previousOut, previousErr
		common.LogWriterMu.Unlock()
	})
	return logs
}

// TestAuditAccountProvisioning covers the audit account (OWASP ASVS 11.5.1,
// 11.3.2/11.3.3, 13.3.2, 16.2.5, 16.3.3, 16.5.3): the shape of the user and
// token rows, the sealed key, the request and group checks, rotation and
// retirement with revocation first, the drift check of every compared
// field, a data-key change, the executor build that refuses before any
// client exists, the reference-channel guard, and server logs free of keys
// and probe text.
func TestAuditAccountProvisioning(t *testing.T) {
	useTestDatabase(t)
	logs := captureServerLogs(t)
	previousDeps := configuredDeps.Load()
	t.Cleanup(func() { configuredDeps.Store(previousDeps) })
	previousQuota, previousAuto, previousCryptoFromEnv, previousRedis := common.QuotaForNewUser, setting.DefaultUseAutoGroup, common.CryptoSecretFromEnv, common.RedisEnabled
	t.Cleanup(func() {
		common.QuotaForNewUser, setting.DefaultUseAutoGroup, common.CryptoSecretFromEnv, common.RedisEnabled = previousQuota, previousAuto, previousCryptoFromEnv, previousRedis
	})
	// No sign-up bonus (it writes a log row) and no Redis in this test.
	common.QuotaForNewUser = 0
	common.RedisEnabled = false
	ctx := context.Background()

	var checked [][2]string
	groupCheck := func(userGroup, tokenGroup string) error {
		checked = append(checked, [2]string{userGroup, tokenGroup})
		if userGroup == "removed" {
			return common.NewMessage("Group {{group}} does not exist", map[string]any{"group": userGroup})
		}
		return nil
	}
	Configure(Deps{AuditGroupCheck: groupCheck})
	countRows := func() [3]int64 {
		var users, tokens, accounts int64
		require.NoError(t, model.DB.Model(&model.User{}).Unscoped().Count(&users).Error)
		require.NoError(t, model.DB.Model(&model.Token{}).Unscoped().Count(&tokens).Error)
		require.NoError(t, model.DB.Model(&model.FpAuditAccount{}).Count(&accounts).Error)
		return [3]int64{users, tokens, accounts}
	}
	var keys []string
	liveToken := func(acc *model.FpAuditAccount) *model.Token {
		token, err := model.GetTokenById(acc.TokenId)
		require.NoError(t, err)
		keys = append(keys, token.Key)
		return token
	}

	acc, err := ProvisionAuditAccount(ctx, AuditAccountRequest{Username: "  fp-audit-1 ", Group: "default", TokenName: "audit"})
	require.NoError(t, err)
	assert.Equal(t, [][2]string{{"default", ""}}, checked)
	user, err := model.GetUserById(acc.UserId, true)
	require.NoError(t, err)
	assert.Equal(t, "fp-audit-1", user.Username)
	assert.Equal(t, "fp-audit-1", user.DisplayName)
	assert.Equal(t, common.RoleCommonUser, user.Role)
	assert.Equal(t, common.UserStatusEnabled, user.Status)
	assert.Equal(t, "default", user.Group)
	assert.Empty(t, user.Email)
	assert.NotEmpty(t, user.Password, "a random password is set and stored hashed")
	assert.Equal(t, acc.UserAuthVersion, user.AuthVersion)
	token := liveToken(acc)
	assert.Equal(t, acc.UserId, token.UserId)
	assert.Equal(t, "audit", token.Name)
	assert.Regexp(t, `^[A-Za-z0-9]{48}$`, token.Key)
	assert.Equal(t, common.TokenStatusEnabled, token.Status)
	assert.Equal(t, int64(-1), token.ExpiredTime)
	assert.True(t, token.UnlimitedQuota)
	assert.False(t, token.ModelLimitsEnabled)
	assert.True(t, token.AllowIps == nil || *token.AllowIps == "")
	assert.Empty(t, token.Group)
	assert.False(t, token.CrossGroupRetry)
	assert.Empty(t, token.AutoGroups)
	assert.True(t, token.AllowUserQuotaQuery)
	assert.Zero(t, token.RemainQuota)
	assert.Equal(t, model.FpAuditAccountStatusActive, acc.Status)
	assert.Equal(t, "default", acc.AccountGroup)
	assert.NotContains(t, acc.TokenKeyEnc, token.Key)
	opened, err := Open(acc.TokenKeyEnc)
	require.NoError(t, err)
	assert.Equal(t, token.Key, string(opened))
	encoded, err := common.Marshal(acc)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), token.Key)
	assert.NotContains(t, string(encoded), acc.TokenKeyEnc)
	require.NoError(t, CheckAuditAccountRows(acc, token.Key))

	before := countRows()
	_, err = ProvisionAuditAccount(ctx, AuditAccountRequest{Username: "fp-audit-x", Group: "default", TokenName: "audit"})
	key, params := fpMessageKey(t, err)
	assert.Equal(t, "An active audit account already exists for group {{group}}", key)
	assert.Equal(t, map[string]any{"group": "default"}, params)
	assert.Equal(t, before, countRows(), "a refused account writes nothing")

	refusals := []struct {
		name string
		req  AuditAccountRequest
		deps *Deps
		key  string
	}{
		{"no username", AuditAccountRequest{Username: "  ", Group: "vip", TokenName: "audit"}, nil, "Invalid parameters"},
		{"long username", AuditAccountRequest{Username: strings.Repeat("u", 21), Group: "vip", TokenName: "audit"}, nil, "Invalid input {{error}}"},
		{"no group", AuditAccountRequest{Username: "fp-audit-x", TokenName: "audit"}, nil, "Invalid parameters"},
		{"no token name", AuditAccountRequest{Username: "fp-audit-x", Group: "vip"}, nil, "Invalid parameters"},
		{"long token name", AuditAccountRequest{Username: "fp-audit-x", Group: "vip", TokenName: strings.Repeat("n", 51)}, nil, "Token name is too long"},
		{"other token group", AuditAccountRequest{Username: "fp-audit-x", Group: "vip", TokenGroup: "vip", TokenName: "audit"}, nil, "Invalid parameters"},
		{"reference group", AuditAccountRequest{Username: "fp-audit-x", Group: ReferenceGroup, TokenName: "audit"}, nil, "Group {{group}} can use the reference group and cannot be audited"},
		{"group check", AuditAccountRequest{Username: "fp-audit-x", Group: "removed", TokenName: "audit"}, nil, "Group {{group}} does not exist"},
		{"no group check", AuditAccountRequest{Username: "fp-audit-x", Group: "vip", TokenName: "audit"}, &Deps{}, "End-to-end audits are not configured"},
	}
	for _, c := range refusals {
		if c.deps != nil {
			Configure(*c.deps)
		}
		_, err := ProvisionAuditAccount(ctx, c.req)
		key, _ := fpMessageKey(t, err)
		assert.Equal(t, c.key, key, c.name)
		Configure(Deps{AuditGroupCheck: groupCheck})
	}
	t.Setenv(DataKeyEnv, "")
	common.CryptoSecretFromEnv = false
	_, err = ProvisionAuditAccount(ctx, AuditAccountRequest{Username: "fp-audit-x", Group: "vip", TokenName: "audit"})
	require.ErrorIs(t, err, ErrDataKeyMissing)
	t.Setenv(DataKeyEnv, testDataKey)
	assert.Equal(t, before, countRows(), "every refusal comes before any write")
	setting.DefaultUseAutoGroup = true
	assert.Equal(t, "auto", DefaultAuditTokenGroup())
	setting.DefaultUseAutoGroup = false
	assert.Equal(t, "", DefaultAuditTokenGroup())

	// The drift check: one row per compared field, each undone afterwards.
	set := func(table string, id int, column string, value any) func() {
		return func() {
			require.NoError(t, model.DB.Table(table).Where("id = ?", id).Update(column, value).Error)
		}
	}
	userCols := func(column string, value, restore any) (func(), func()) {
		return set("users", acc.UserId, column, value), set("users", acc.UserId, column, restore)
	}
	tokenCols := func(column string, value, restore any) (func(), func()) {
		return set("tokens", acc.TokenId, column, value), set("tokens", acc.TokenId, column, restore)
	}
	softDelete := func(table string, id int) (func(), func()) {
		return set(table, id, "deleted_at", time.Now()), set(table, id, "deleted_at", nil)
	}
	otherKey := "OtherKey0123456789abcdefghijklmnopqrstuvwxyzABCD"
	drift := []struct {
		field  string
		values []string
		edit   func() (func(), func())
	}{
		{"user", nil, func() (func(), func()) { return softDelete("users", acc.UserId) }},
		{"user.status", nil, func() (func(), func()) {
			return userCols("status", common.UserStatusDisabled, common.UserStatusEnabled)
		}},
		{"user.role", nil, func() (func(), func()) { return userCols("role", common.RoleAdminUser, common.RoleCommonUser) }},
		{"user.group", []string{"vip-drift"}, func() (func(), func()) { return userCols("group", "vip-drift", "default") }},
		{"user.auth_version", nil, func() (func(), func()) {
			return userCols("auth_version", acc.UserAuthVersion+1, acc.UserAuthVersion)
		}},
		{"token", nil, func() (func(), func()) { return softDelete("tokens", acc.TokenId) }},
		{"token.user_id", nil, func() (func(), func()) { return tokenCols("user_id", acc.UserId+1000, acc.UserId) }},
		{"token.status", nil, func() (func(), func()) {
			return tokenCols("status", common.TokenStatusDisabled, common.TokenStatusEnabled)
		}},
		{"token.group", []string{"vip-drift"}, func() (func(), func()) { return tokenCols("group", "vip-drift", "") }},
		{"token.expired_time", nil, func() (func(), func()) { return tokenCols("expired_time", int64(4102444800), int64(-1)) }},
		{"token.unlimited_quota", nil, func() (func(), func()) { return tokenCols("unlimited_quota", false, true) }},
		{"token.model_limits_enabled", nil, func() (func(), func()) { return tokenCols("model_limits_enabled", true, false) }},
		{"token.allow_ips", []string{"10.9.8.7"}, func() (func(), func()) { return tokenCols("allow_ips", "10.9.8.7", "") }},
		{"token.cross_group_retry", nil, func() (func(), func()) { return tokenCols("cross_group_retry", true, false) }},
		{"token.auto_groups", []string{"vip-drift"}, func() (func(), func()) { return tokenCols("auto_groups", `["vip-drift"]`, "") }},
		{"token.key", []string{otherKey, token.Key}, func() (func(), func()) { return tokenCols("key", otherKey, token.Key) }},
	}
	for _, c := range drift {
		apply, undo := c.edit()
		apply()
		err := CheckAuditAccountRows(acc, token.Key)
		require.ErrorIs(t, err, ErrAuditAccountTampered, c.field)
		key, params := fpMessageKey(t, err)
		assert.Equal(t, "Audit account {{id}} no longer matches its user and token ({{field}})", key, c.field)
		assert.Equal(t, map[string]any{"id": acc.Id, "field": c.field}, params)
		for _, value := range c.values {
			assert.NotContains(t, err.Error(), value, "%s: the message names the field, never its value", c.field)
		}
		undo()
		require.NoError(t, CheckAuditAccountRows(acc, token.Key), "%s undone", c.field)
	}
	require.NoError(t, model.DB.Table("users").Where("id = ?", acc.UserId).Updates(map[string]any{"quota": 12345, "used_quota": 77, "request_count": 3}).Error)
	require.NoError(t, model.DB.Table("tokens").Where("id = ?", acc.TokenId).Updates(map[string]any{"remain_quota": 5, "used_quota": 77, "accessed_time": time.Now().Unix()}).Error)
	require.NoError(t, CheckAuditAccountRows(acc, token.Key), "normal use is not drift")
	require.NoError(t, CheckAuditAccountRows(acc, token.Key))
	failQuery := errors.New("database unavailable")
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register("fp_test_fail_query", func(db *gorm.DB) { _ = db.AddError(failQuery) }))
	err = CheckAuditAccountRows(acc, token.Key)
	require.NoError(t, model.DB.Callback().Query().Remove("fp_test_fail_query"))
	require.ErrorIs(t, err, failQuery, "a database error is returned as it is")
	assert.NotErrorIs(t, err, ErrAuditAccountTampered)

	// The executor build: every check runs before a client exists.
	marker := "PROBE-MARKER-7f3c"
	site := newE2ESite(t, answer(500, "application/json", nil, `{"error":{"message":"upstream echoed `+marker+`","type":"server_error"}}`))
	var clients []E2ETarget
	newClient := func(target E2ETarget) (*http.Client, error) {
		clients = append(clients, target)
		return site.Client(), nil
	}
	settings := &operation_setting.FingerprintSetting{}
	labDeps := Deps{AuditGroupCheck: groupCheck, NewE2EClient: newClient, E2ELabOrigin: site.URL}
	executor, target, err := NewAuditAccountExecutor(acc, settings, labDeps, testClientProfile)
	require.NoError(t, err)
	assert.Equal(t, E2ETarget{Origin: site.URL, Policy: OriginPolicyLab}, target)
	assert.Equal(t, []E2ETarget{target}, clients)
	assert.Equal(t, token.Key, executor.cfg.TokenKey, "the opened sealed copy is sent")
	out, err := executor.Do(ctx, ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "model-a", Messages: []ProbeMessage{{Role: RoleUser, Content: marker}}})
	require.NoError(t, err)
	assert.Equal(t, FailureUpstream, ClassifyE2EFailure(out, err))
	r, _ := site.last(t)
	assert.Equal(t, "Bearer sk-"+token.Key, r.Header.Get("Authorization"))
	executor.Close()

	clients = nil
	buildRefusals := []struct {
		name  string
		setup func() (func(), func())
		deps  Deps
		check func(t *testing.T, err error)
	}{
		{"drift", func() (func(), func()) { return userCols("group", "vip-drift", "default") }, labDeps, func(t *testing.T, err error) {
			require.ErrorIs(t, err, ErrAuditAccountTampered)
		}},
		{"group check", func() (func(), func()) { return userCols("group", "removed", "default") }, labDeps, func(t *testing.T, err error) {
			require.ErrorIs(t, err, ErrAuditAccountTampered, "drift is found before the group check runs")
		}},
		{"no client builder", nil, Deps{AuditGroupCheck: groupCheck, E2ELabOrigin: site.URL}, func(t *testing.T, err error) {
			key, _ := fpMessageKey(t, err)
			assert.Equal(t, "End-to-end audits are not configured", key)
		}},
		{"no base URL", nil, Deps{AuditGroupCheck: groupCheck, NewE2EClient: newClient}, func(t *testing.T, err error) {
			key, _ := fpMessageKey(t, err)
			assert.Equal(t, "The public API base URL of end-to-end audits is not configured", key)
		}},
		{"refusing group check", nil, Deps{AuditGroupCheck: func(string, string) error {
			return common.NewMessage("Group {{group}} can use the reference group and cannot be audited", map[string]any{"group": "default"})
		}, NewE2EClient: newClient, E2ELabOrigin: site.URL}, func(t *testing.T, err error) {
			key, _ := fpMessageKey(t, err)
			assert.Equal(t, "Group {{group}} can use the reference group and cannot be audited", key)
		}},
		{"data key changed", func() (func(), func()) {
			return func() { t.Setenv(DataKeyEnv, strings.Repeat("cd", 32)) }, func() { t.Setenv(DataKeyEnv, testDataKey) }
		}, labDeps, func(t *testing.T, err error) {
			require.ErrorIs(t, err, ErrAuditAccountKeyUnreadable)
			key, _ := fpMessageKey(t, err)
			assert.Equal(t, "The audit account key cannot be decrypted; rotate the audit account", key)
		}},
	}
	for _, c := range buildRefusals {
		undo := func() {}
		if c.setup != nil {
			var apply func()
			apply, undo = c.setup()
			apply()
		}
		executor, _, err := NewAuditAccountExecutor(acc, settings, c.deps, testClientProfile)
		undo()
		assert.Nil(t, executor, c.name)
		c.check(t, err)
	}
	assert.Empty(t, clients, "no client is built for a refused account")

	// Rotation: an atomic swap in the same groups, then the old token is
	// revoked; the old user stays.
	rotated, revokeErr, err := RotateAuditAccount(ctx, acc.Id, AuditAccountRequest{Username: "fp-audit-2", Group: "ignored", TokenName: "audit"})
	require.NoError(t, err)
	require.NoError(t, revokeErr)
	newToken := liveToken(rotated)
	assert.Equal(t, "default", rotated.AccountGroup)
	assert.Equal(t, "", rotated.TokenGroup)
	require.NoError(t, CheckAuditAccountRows(rotated, newToken.Key))
	old, err := model.GetFpAuditAccount(acc.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpAuditAccountStatusRetired, old.Status)
	assert.Equal(t, rotated.Id, old.ReplacedBy)
	assert.Empty(t, old.TokenKeyEnc, "the sealed copy is wiped")
	_, err = model.GetTokenById(acc.TokenId)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound, "the old token is revoked")
	_, err = model.GetUserById(acc.UserId, false)
	require.NoError(t, err, "the old user is kept")
	active, err := model.GetActiveFpAuditAccount("default")
	require.NoError(t, err)
	assert.Equal(t, rotated.Id, active.Id)
	_, _, err = RotateAuditAccount(ctx, acc.Id, AuditAccountRequest{Username: "fp-audit-3", TokenName: "audit"})
	key, _ = fpMessageKey(t, err)
	assert.Equal(t, "Audit account {{id}} is retired", key)
	_, _, err = RotateAuditAccount(ctx, 9999, AuditAccountRequest{Username: "fp-audit-3", TokenName: "audit"})
	key, _ = fpMessageKey(t, err)
	assert.Equal(t, "Audit account {{id}} was not found", key)
	_, _, err = NewAuditAccountExecutor(old, settings, labDeps, testClientProfile)
	key, _ = fpMessageKey(t, err)
	assert.Equal(t, "Audit account {{id}} is retired", key)

	// A rotation whose old-token delete fails leaves the new account live
	// and answers with the revocation message.
	failDelete := errors.New("token delete refused")
	require.NoError(t, model.DB.Callback().Delete().Before("gorm:delete").Register("fp_test_fail_token_delete", func(db *gorm.DB) {
		if db.Statement.Table == "tokens" {
			_ = db.AddError(failDelete)
		}
	}))
	removeDeleteFailure := func() { _ = model.DB.Callback().Delete().Remove("fp_test_fail_token_delete") }
	t.Cleanup(removeDeleteFailure)
	third, revokeErr, err := RotateAuditAccount(ctx, rotated.Id, AuditAccountRequest{Username: "fp-audit-3", TokenName: "audit"})
	require.NoError(t, err)
	key, params = fpMessageKey(t, revokeErr)
	assert.Equal(t, "The old token of audit account {{id}} could not be revoked; check that account again to retry", key)
	assert.Equal(t, map[string]any{"id": rotated.Id}, params)
	thirdToken := liveToken(third)
	require.NoError(t, CheckAuditAccountRows(third, thirdToken.Key), "the new account is live")
	_, err = model.GetTokenById(rotated.TokenId)
	require.NoError(t, err, "the old token is still live until a retry")
	assert.Contains(t, logs.String(), common.LogText("fingerprint audit account %d was rotated to account %d, but its old token %d could not be revoked", rotated.Id, third.Id, rotated.TokenId))

	// Retirement revokes first: a failed delete changes nothing.
	err = RetireAuditAccount(ctx, third.Id)
	require.ErrorIs(t, err, failDelete)
	still, err := model.GetFpAuditAccount(third.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpAuditAccountStatusActive, still.Status)
	assert.Equal(t, third.TokenKeyEnc, still.TokenKeyEnc)
	removeDeleteFailure()
	require.NoError(t, RetireAuditAccount(ctx, third.Id))
	retired, err := model.GetFpAuditAccount(third.Id)
	require.NoError(t, err)
	assert.Equal(t, model.FpAuditAccountStatusRetired, retired.Status)
	assert.Empty(t, retired.TokenKeyEnc)
	_, err = model.GetTokenById(third.TokenId)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	key, _ = fpMessageKey(t, RetireAuditAccount(ctx, third.Id))
	assert.Equal(t, "Audit account {{id}} is retired", key)
	key, _ = fpMessageKey(t, RetireAuditAccount(ctx, 9999))
	assert.Equal(t, "Audit account {{id}} was not found", key)
	active, err = model.GetActiveFpAuditAccount("default")
	require.NoError(t, err)
	assert.Nil(t, active)

	// Reference channels belong to the reference group alone.
	for i, group := range []string{ReferenceGroup, "default," + ReferenceGroup, ReferenceGroup + ",vip", ""} {
		require.NoError(t, model.DB.Create(&model.Channel{Id: 31 + i, Type: constant.ChannelTypeOpenAI, Name: fmt.Sprintf("ref-%d", i), Key: "sk-channel", Group: group, Status: common.ChannelStatusEnabled}).Error)
	}
	require.NoError(t, CheckReferenceChannelGroups(nil))
	require.NoError(t, CheckReferenceChannelGroups([]int{31}))
	for _, id := range []int{32, 33, 34} {
		key, params := fpMessageKey(t, CheckReferenceChannelGroups([]int{31, id}))
		assert.Equal(t, "Reference channel {{id}} must belong only to group {{group}}", key)
		assert.Equal(t, map[string]any{"id": id, "group": ReferenceGroup}, params)
	}
	require.ErrorIs(t, CheckReferenceChannelGroups([]int{99}), gorm.ErrRecordNotFound)

	text := logs.String()
	for _, k := range keys {
		assert.NotContains(t, text, k)
	}
	assert.NotContains(t, text, "sk-")
	assert.NotContains(t, text, marker)
	assert.NotContains(t, text, user.Password)
}

// TestRootNotices covers the one root notice path: every kind renders in
// the three backend languages with its own params and is sent as its own
// notice type; a notice is sent at most once per kind, subject and interval
// (a week for baseline_stale); it is marked only after a send reached a
// root user, so a dropped one goes out at the next occasion; and a notice
// whose subject or params break the notice table is refused before anything
// is sent or stored.
func TestRootNotices(t *testing.T) {
	useTestDatabase(t)
	require.NoError(t, i18n.Init())
	previousDeps := configuredDeps.Load()
	t.Cleanup(func() { configuredDeps.Store(previousDeps) })

	type delivered struct {
		notifyType       string
		subject, content map[string]string
	}
	var sent []delivered
	count := 1
	start := time.Unix(1_800_000_000, 0)
	now := start
	languages := []string{i18n.LangEn, i18n.LangZhCN, i18n.LangZhTW}
	Configure(Deps{
		Now: func() time.Time { return now },
		NotifyRoot: func(notifyType string, render func(lang string) (string, string)) int {
			d := delivered{notifyType: notifyType, subject: map[string]string{}, content: map[string]string{}}
			for _, lang := range languages {
				d.subject[lang], d.content[lang] = render(lang)
			}
			sent = append(sent, d)
			return count
		},
	})
	notices := func() []model.FpAdminNotice {
		var rows []model.FpAdminNotice
		require.NoError(t, model.DB.Order("id").Find(&rows).Error)
		return rows
	}

	const modelKey = "vendor/model-a"
	kinds := []struct {
		kind, subject string
		params        map[string]any
	}{
		{NoticeLogSelfCheckFailed, "log", map[string]any{"Size": 1201}},
		{NoticeLogKeyProblem, "log", map[string]any{"Problem": "mismatch"}},
		{NoticeAnchorOverdue, "log", map[string]any{"Hours": 37}},
		{NoticeOTSCalendarsShort, "checkpoint:1201", map[string]any{"Size": 1201, "Accepted": 2}},
		{NoticeOTSUnconfirmed, "anchor:42", map[string]any{"Id": 42, "Size": 1201}},
		{NoticeRekorFailed, "anchor:43", map[string]any{"Id": 43, "Size": 1201, "Class": "http_400"}},
		{NoticeAnchorKeyMissing, "log", nil},
		{NoticeAuditAccountUnfunded, "account:5", map[string]any{"Id": 5}},
		{NoticeAuditAccountLowBalance, "account:5", map[string]any{"Id": 5, "Quota": 12345}},
		{NoticeAuditAccountUnauthorized, "account:5", map[string]any{"Id": 5}},
		{NoticeAuditAccountTampered, "account:5", map[string]any{"Id": 5, "Field": "token_key"}},
		{NoticeE2ENetworkRefused, "origin:api.example.com", map[string]any{"Host": "api.example.com"}},
		{NoticeE2EOriginRedirect, "origin:api.example.com", map[string]any{"Host": "api.example.com"}},
		{NoticeAuditAccountKeyUnreadable, "account:5", map[string]any{"Id": 5}},
		{NoticeModelUnavailable, "model:" + modelKey, map[string]any{"Model": modelKey, "Group": "default"}},
		{NoticePassiveAlarm, modelKey + "/latency_shift:tps_ns", map[string]any{"Model": modelKey, "Detector": "latency_shift:tps_ns", "Action": "confirm_enqueued"}},
		{NoticeBaselineStale, "baseline:3", map[string]any{"Id": 3, "Model": modelKey, "Source": "official", "Reason": "drift_reject"}},
		{NoticeBaselineAging, "baseline:4", map[string]any{"Id": 4, "Model": modelKey, "Days": 10}},
		{NoticeDriftFailed, "baseline:5", map[string]any{"Id": 5, "Model": modelKey, "Run": 77, "Class": "timeout"}},
		{NoticeBankLow, "bank:kbf:" + modelKey, map[string]any{"Model": modelKey, "Layer": "kbf", "Eligible": 1, "Days": 3}},
		{NoticeConfirmUnresolved, "model:" + modelKey, map[string]any{"Model": modelKey, "Run": 78, "Attempts": 3}},
		{NoticeIncidentOpened, "incident:9", map[string]any{"Id": 9, "Model": modelKey, "Path": "e2e"}},
		{NoticeL1Flag, "model:" + modelKey, map[string]any{"Model": modelKey, "Run": 79, "Outcome": "l1_mismatch"}},
		{NoticeL0Flag, "model:" + modelKey, map[string]any{"Model": modelKey, "Run": 79, "Outcome": "l0_failed"}},
		{NoticeChannelReject, "channel:7:" + modelKey, map[string]any{"Model": modelKey, "Channel": 7, "Run": 80}},
		{NoticeBudgetFrequencyLowered, "budget:e2e:2027-01-15", map[string]any{"Pool": "e2e", "Day": "2027-01-15", "Skipped": 2}},
		{NoticeBudgetConfirmOverdraft, "budget:e2e:2027-01-15", map[string]any{"Pool": "e2e", "Day": "2027-01-15", "Tokens": int64(5000)}},
		{NoticeMethodIncompatible, "model:" + modelKey, map[string]any{"Model": modelKey, "Version": "v3", "Baseline": 3}},
		{NoticeLineupReviewPending, "lineup", map[string]any{"Count": 2}},
		{NoticeAuditStopped, "model:" + modelKey, map[string]any{"Model": modelKey, "Run": 81, "Reason": "account_forbidden"}},
		{NoticeAccountMissing, "group:vip", map[string]any{"Group": "vip", "Model": modelKey}},
		{NoticeReferenceGroupLeak, "reference:11", map[string]any{"Reference": 11, "Run": 82}},
		{NoticeReferenceGroupLeak, "group:vip", map[string]any{"Group": "vip", "Run": 83}},
	}
	rendered := map[string]delivered{}
	for _, c := range kinds {
		ok, err := NotifyRoot(c.kind, c.subject, c.params)
		require.NoError(t, err, c.kind)
		require.True(t, ok, c.kind)
		got := sent[len(sent)-1]
		rendered[c.kind] = got
		assert.Equal(t, "fingerprint_"+c.kind, got.notifyType)
		for _, lang := range languages {
			for _, text := range []string{got.subject[lang], got.content[lang]} {
				assert.NotEmpty(t, text, "%s %s", c.kind, lang)
				assert.NotContains(t, text, "fingerprint.", "%s %s: the key was not found", c.kind, lang)
				assert.NotContains(t, text, "{{", "%s %s", c.kind, lang)
				assert.NotContains(t, text, "<no value>", "%s %s: the text uses a param the kind does not carry", c.kind, lang)
			}
			for _, value := range c.params {
				assert.Contains(t, got.content[lang], fmt.Sprint(value), "%s %s", c.kind, lang)
			}
		}
		assert.NotEqual(t, got.subject[i18n.LangEn], got.subject[i18n.LangZhCN], c.kind)
		assert.NotEqual(t, got.subject[i18n.LangZhCN], got.subject[i18n.LangZhTW], c.kind)
	}
	assert.Len(t, rendered, 32)
	for kind := range noticeKinds {
		assert.Contains(t, rendered, kind, "kind %s is not rendered by this test", kind)
	}
	assert.True(t, strings.HasSuffix(rendered[NoticeBaselineStale].content[i18n.LangEn], "Review the re-registration estimate under Model fingerprint → References; nothing is spent until you confirm it."))
	assert.Equal(t, "Model fingerprint audit: channel 7 rejected for model vendor/model-a", rendered[NoticeChannelReject].subject[i18n.LangEn])
	assert.Equal(t, "模型指纹审计：渠道 7 上的模型 vendor/model-a 被判定为拒绝", rendered[NoticeChannelReject].subject[i18n.LangZhCN])
	require.Len(t, notices(), len(kinds), "kinds sharing a subject do not mute each other")
	var reject model.FpAdminNotice
	require.NoError(t, model.DB.Where("kind = ? AND subject = ?", NoticeChannelReject, "channel:7:"+modelKey).First(&reject).Error)
	assert.Equal(t, start.Unix(), reject.LastSentAt)
	assert.Equal(t, int64(1), reject.SentCount)
	assert.Equal(t, `{"Channel":7,"Model":"vendor/model-a","Run":80}`, reject.LastDetail, "the row keeps the params, never the text")

	// Dedupe per kind and subject, after a send only. Subjects that differ
	// only in case, accents or a trailing space are distinct on every
	// database, MySQL's case-insensitive collations included.
	longModel, longDetector := strings.Repeat("m", 128), strings.Repeat("d", 32)
	longPassive := longModel + "/" + longDetector
	rejectB := map[string]any{"Model": "model-b", "Channel": 8, "Run": 90}
	rejectC := map[string]any{"Model": "model-c", "Channel": 8, "Run": 91}
	stoppedD := map[string]any{"Model": "model-d", "Run": 92, "Reason": "account_forbidden"}
	staleBaseline := map[string]any{"Id": 30, "Model": "model-e", "Source": "official", "Reason": "drift_reject"}
	passiveLong := map[string]any{"Model": longModel, "Detector": longDetector, "Action": "confirm_enqueued"}
	l1Flag := func(key string) map[string]any {
		return map[string]any{"Model": key, "Run": 93, "Outcome": "l1_mismatch"}
	}
	steps := []struct {
		name          string
		after         int64
		kind, subject string
		params        map[string]any
		count         int
		wantSent      bool
		wantCall      bool
	}{
		{"first REJECT of a channel and model", 0, NoticeChannelReject, "channel:8:model-b", rejectB, 1, true, true},
		{"same channel and model within 24 hours", 23 * 3600, NoticeChannelReject, "channel:8:model-b", rejectB, 1, false, false},
		{"another model on the same channel", 23 * 3600, NoticeChannelReject, "channel:8:model-c", rejectC, 1, true, true},
		{"same channel and model after 24 hours", 24 * 3600, NoticeChannelReject, "channel:8:model-b", rejectB, 1, true, true},
		{"a send that reached no root user", 0, NoticeAuditStopped, "model:model-d", stoppedD, 0, false, true},
		{"is sent at the next occasion", 60, NoticeAuditStopped, "model:model-d", stoppedD, 1, true, true},
		{"stale baseline", 0, NoticeBaselineStale, "baseline:30", staleBaseline, 1, true, true},
		{"stale baseline a day later", 24 * 3600, NoticeBaselineStale, "baseline:30", staleBaseline, 1, false, false},
		{"stale baseline just before a week", 7*24*3600 - 1, NoticeBaselineStale, "baseline:30", staleBaseline, 1, false, false},
		{"stale baseline after a week", 7 * 24 * 3600, NoticeBaselineStale, "baseline:30", staleBaseline, 1, true, true},
		{"subject longer than the column", 0, NoticePassiveAlarm, longPassive, passiveLong, 1, true, true},
		{"the same long subject within 24 hours", 3600, NoticePassiveAlarm, longPassive, passiveLong, 1, false, false},
		{"model key in upper case", 0, NoticeL1Flag, "model:Vendor/Model-F", l1Flag("Vendor/Model-F"), 1, true, true},
		{"the same model key in lower case", 0, NoticeL1Flag, "model:vendor/model-f", l1Flag("vendor/model-f"), 1, true, true},
		{"the same model key with an accent", 0, NoticeL1Flag, "model:vendor/modèl-f", l1Flag("vendor/modèl-f"), 1, true, true},
		{"the same model key with a trailing space", 0, NoticeL1Flag, "model:vendor/model-f ", l1Flag("vendor/model-f "), 1, true, true},
		{"the lower-case key within 24 hours", 3600, NoticeL1Flag, "model:vendor/model-f", l1Flag("vendor/model-f"), 1, false, false},
	}
	for _, s := range steps {
		now = start.Add(time.Duration(s.after) * time.Second)
		count = s.count
		calls := len(sent)
		ok, err := NotifyRoot(s.kind, s.subject, s.params)
		require.NoError(t, err, s.name)
		assert.Equal(t, s.wantSent, ok, s.name)
		assert.Equal(t, s.wantCall, len(sent) > calls, s.name)
	}
	count = 1
	rows := notices()[len(kinds):]
	require.Len(t, rows, 9)
	sentCounts := make([]int64, len(rows))
	for i, row := range rows {
		sentCounts[i] = row.SentCount
	}
	assert.Equal(t, []int64{2, 1, 1, 2, 1, 1, 1, 1, 1}, sentCounts)
	assert.Equal(t, "model:model-d", rows[2].Subject)
	assert.Equal(t, start.Unix()+60, rows[2].LastSentAt, "marked when the retry went out")
	assert.Equal(t, start.Unix()+7*24*3600, rows[3].LastSentAt)
	assert.True(t, strings.HasPrefix(rows[4].Subject, "sha256:"))

	// Refused before anything is sent or stored: no subject or param
	// outside the notice table reaches a root user, and a notice without
	// all of its params never mutes the complete one. Each row breaks one
	// rule only.
	stoppedE := map[string]any{"Model": "model-e", "Run": 1, "Reason": "account_forbidden"}
	refusals := []struct {
		name, kind, subject string
		params              map[string]any
	}{
		{"unknown kind", "fingerprint_alert", "log", nil},
		{"channel subject without the model", NoticeChannelReject, "channel:7", map[string]any{"Model": "model-e", "Channel": 7, "Run": 1}},
		{"subject of another kind", NoticeAnchorOverdue, "model:model-e", map[string]any{"Hours": 30}},
		{"id that is not a number", NoticeOTSUnconfirmed, "anchor:x", map[string]any{"Id": 1, "Size": 2}},
		{"empty subject", NoticeLineupReviewPending, "", map[string]any{"Count": 1}},
		{"subject with a line break", NoticeAuditStopped, "model:a\nb", stoppedE},
		{"subject that is not UTF-8", NoticeL1Flag, "model:bad\xff", l1Flag("bad")},
		{"params missing", NoticeAuditStopped, "model:model-e", map[string]any{"Model": "model-e"}},
		{"group named under a reference subject", NoticeReferenceGroupLeak, "reference:1", map[string]any{"Group": "vip", "Run": 3}},
		{"both a reference and a group", NoticeReferenceGroupLeak, "reference:1", map[string]any{"Reference": 1, "Group": "vip", "Run": 3}},
		{"param the kind does not carry", NoticeAuditStopped, "model:model-e", map[string]any{"Model": "model-e", "Run": 1, "Reason": "account_forbidden", "Body": "x"}},
		{"token as a param", NoticeAuditAccountUnauthorized, "account:5", map[string]any{"Id": 5, "Token": "sk-secret"}},
		{"upstream body as a code", NoticeAuditStopped, "model:model-e", map[string]any{"Model": "model-e", "Run": 1, "Reason": strings.Repeat("upstream body ", 20)}},
		{"multi-line text", NoticeRekorFailed, "anchor:44", map[string]any{"Id": 44, "Size": 1201, "Class": "line\nline"}},
		{"error value", NoticeAuditStopped, "model:model-e", map[string]any{"Model": "model-e", "Run": 1, "Reason": errors.New("upstream answer")}},
		{"fraction", NoticeBaselineAging, "baseline:4", map[string]any{"Id": 4, "Model": "model-e", "Days": 1.5}},
	}
	stored := len(notices())
	for _, r := range refusals {
		calls := len(sent)
		ok, err := NotifyRoot(r.kind, r.subject, r.params)
		require.Error(t, err, r.name)
		assert.False(t, ok, r.name)
		assert.Equal(t, calls, len(sent), r.name)
		assert.Len(t, notices(), stored, r.name)
	}
	ok, err := NotifyRoot(NoticeAuditStopped, "model:model-e", stoppedE)
	require.NoError(t, err)
	assert.True(t, ok, "the refused notices muted nothing")

	// Without a configured sender nothing is sent or marked.
	Configure(Deps{Now: func() time.Time { return now }})
	stored = len(notices())
	ok, err = NotifyRoot(NoticeLineupReviewPending, "lineup", map[string]any{"Count": 3})
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Len(t, notices(), stored)
}

// fakeFillerSource is a filler source that FillerCount sees; no plan asks
// it for a filler.
type fakeFillerSource struct{}

func (fakeFillerSource) Filler(context.Context, AuditedModel, Protocol, stats.Rand) (ProbeRequest, string, error) {
	return ProbeRequest{}, "", errors.New("fingerprint test: no filler")
}

// lineupTestSessions are n synthetic LINEUP sessions of four turns.
func lineupTestSessions(n int) []LineupSession {
	sessions := make([]LineupSession, n)
	for i := range sessions {
		s := LineupSession{ID: NewProbeItemID(), Lang: "en", Topic: fmt.Sprintf("Garden plan %d", i)}
		for turn := 1; turn <= 4; turn++ {
			s.Turns = append(s.Turns, LineupTurn{User: fmt.Sprintf("Step %d of garden plan %d, please.", turn, i),
				Assistant: fmt.Sprintf("Here is step %d of garden plan %d.", turn, i)})
		}
		s.Turns[3].Assistant = ""
		sessions[i] = s
	}
	return sessions
}

// TestAuditPlan checks the plan of an audit run (dr §6.5, §7.7): how many
// requests each layer gets, where each falls on the window, the KBF gap and
// round numbering, the stream flags, the spare LINEUP turn, the fillers,
// the refusals, and the plan hash that commits to all of it.
func TestAuditPlan(t *testing.T) {
	suite := DefaultAuditSuite()
	const start, window = int64(1_000_000), int64(3 * 3600)
	ids := func(prefix string, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%s%02d", prefix, i)
		}
		return out
	}
	picks := []LineupPick{{"s1", 2}, {"s2", 4}, {"s3", 3}, {"s4", 2}, {"s5", 5}}
	in := PlanInput{Kind: model.FpRunKindE2E, Start: start, Window: window, L1Strings: ids("tok_", 10), L1Rounds: 3,
		KBFItems: ids("kbf", 60), KBFRounds: 2, FCQuestions: ids("fc", 16), FCSamples: 10, Lineup: picks, L0: true, StreamShare: 0.5}
	rows, err := BuildAuditPlan(in, suite, stats.NewSeededRand(1))
	require.NoError(t, err)

	// at is the window time at fraction f, as the plan floors it.
	at := func(f float64) int64 { return start + int64(math.Floor(float64(window)*f)) }
	byLayer := map[string][]model.FpRunRequest{}
	counts := map[string]int{}
	for i, row := range rows {
		assert.Equal(t, i+1, row.Seq, "rows are numbered in due order")
		if i > 0 {
			assert.LessOrEqual(t, rows[i-1].DueAt, row.DueAt)
		}
		assert.Equal(t, [4]any{0, int64(0), model.FpRunRequestStatusPlanned, model.FpSlotRoleAudited},
			[4]any{row.ParentSeq, row.RunId, row.Status, row.SlotRole})
		assert.True(t, row.DueAt >= start && row.DueAt < start+window, "row %d is due on the window", row.Seq)
		byLayer[row.Layer] = append(byLayer[row.Layer], row)
		counts[row.Layer]++
	}
	assert.Equal(t, map[string]int{LayerL1: 18, LayerKBF: 120, LayerFC: 160, LayerLineup: 5, LayerL0: 1}, counts)

	// L1: six distinct strings per round, in the round's part of the window,
	// never streamed.
	rounds := map[int][]model.FpRunRequest{}
	for _, row := range byLayer[LayerL1] {
		rounds[row.Round] = append(rounds[row.Round], row)
		assert.False(t, row.Stream, "L1 never streams")
	}
	require.Len(t, rounds, 3)
	for round, rowsOfRound := range rounds {
		placement := suite.Schedule.L1Placement[round-1]
		asked, indexes := map[string]bool{}, []int{}
		for _, row := range rowsOfRound {
			asked[row.ProbeId] = true
			indexes = append(indexes, row.SampleIdx)
			assert.True(t, row.DueAt >= at(placement[0]) && row.DueAt <= at(placement[1]), "round %d at %d", round, row.DueAt-start)
		}
		slices.Sort(indexes)
		assert.Len(t, asked, 6, "round %d asks distinct strings", round)
		assert.Equal(t, []int{0, 1, 2, 3, 4, 5}, indexes)
	}

	// KBF: two requests per item, at least 15 minutes apart, numbered by
	// planned time.
	items := map[string][]model.FpRunRequest{}
	streamed := 0
	for _, row := range append(slices.Clone(byLayer[LayerKBF]), byLayer[LayerFC]...) {
		if row.Stream {
			streamed++
		}
		if row.Layer == LayerKBF {
			items[row.ProbeId] = append(items[row.ProbeId], row)
		}
	}
	assert.Len(t, items, 60)
	for id, pair := range items {
		require.Len(t, pair, 2, id)
		assert.Equal(t, [2]int{1, 2}, [2]int{pair[0].Round, pair[1].Round}, "item %s: round 1 is the earlier request", id)
		assert.GreaterOrEqual(t, pair[1].DueAt-pair[0].DueAt, int64(suite.Schedule.KBFMinGapSeconds), id)
	}
	assert.True(t, streamed > 0 && streamed < 280, "about half of the KBF and FC requests stream: %d", streamed)

	// FC: ten fresh samples per question.
	samples := map[string][]int{}
	for _, row := range byLayer[LayerFC] {
		samples[row.ProbeId] = append(samples[row.ProbeId], row.SampleIdx)
	}
	assert.Len(t, samples, 16)
	for id, s := range samples {
		slices.Sort(s)
		assert.Equal(t, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, s, id)
	}

	// LINEUP: four turns in [0.05, 0.95] of the window, the spare
	// conditional in its last tenth.
	for _, row := range byLayer[LayerLineup] {
		assert.Equal(t, picks[row.SampleIdx].ProbeID(), row.ProbeId)
		if row.SampleIdx < 4 {
			assert.False(t, row.Conditional)
			assert.True(t, row.DueAt >= at(0.05) && row.DueAt <= at(0.95), "turn %d", row.SampleIdx)
		} else {
			assert.True(t, row.Conditional, "the spare is conditional")
			assert.True(t, row.DueAt >= at(0.9), "the spare falls in the last tenth")
		}
	}
	l0 := byLayer[LayerL0][0]
	assert.Equal(t, LayerL0, l0.ProbeId)
	assert.False(t, l0.Stream, "L0 never streams")
	assert.True(t, l0.DueAt >= at(0.2) && l0.DueAt <= at(0.8))

	// The plan is a function of its random source.
	again, err := BuildAuditPlan(in, suite, stats.NewSeededRand(1))
	require.NoError(t, err)
	assert.Equal(t, rows, again)
	other, err := BuildAuditPlan(in, suite, stats.NewSeededRand(2))
	require.NoError(t, err)
	assert.NotEqual(t, rows, other)

	// Stream shares 0 and 1; drift never streams and, without a window, is
	// due at its start.
	for _, c := range []struct {
		kind   string
		share  float64
		window int64
		want   bool
	}{
		{model.FpRunKindE2E, 0, window, false},
		{model.FpRunKindE2E, 1, window, true},
		{model.FpRunKindDrift, 1, 0, false},
	} {
		variant := in
		variant.Kind, variant.StreamShare, variant.Window = c.kind, c.share, c.window
		rows, err := BuildAuditPlan(variant, suite, stats.NewSeededRand(3))
		require.NoError(t, err, c)
		for _, row := range rows {
			want := c.want && row.Layer != LayerL1 && row.Layer != LayerL0
			assert.Equal(t, want, row.Stream, "%v %s", c, row.Layer)
			if c.window == 0 {
				assert.Equal(t, start, row.DueAt)
			}
		}
	}

	// Fillers: none without a source, else round(ratio × probe slots).
	for _, c := range []struct {
		source FillerSource
		ratio  float64
		slots  int
		want   int
	}{
		{nil, 1, 304, 0},
		{fakeFillerSource{}, 1, 10, 10},
		{fakeFillerSource{}, 0.25, 10, 3},
		{fakeFillerSource{}, 0, 10, 0},
		{fakeFillerSource{}, math.NaN(), 10, 0},
		{fakeFillerSource{}, math.Inf(1), 10, 0},
		{fakeFillerSource{}, 1, 0, 0},
	} {
		assert.Equal(t, c.want, FillerCount(c.source, c.ratio, c.slots), "%v %v %v", c.source, c.ratio, c.slots)
	}
	withFillers := in
	withFillers.Fillers, withFillers.StreamShare = 3, 1
	filled, err := BuildAuditPlan(withFillers, suite, stats.NewSeededRand(1))
	require.NoError(t, err)
	var fillers []int
	for _, row := range filled {
		if row.Layer == LayerFiller {
			assert.Equal(t, model.FpSlotRoleFiller, row.SlotRole)
			assert.True(t, row.Stream, "fillers follow the stream policy")
			fillers = append(fillers, row.SampleIdx)
		}
	}
	slices.Sort(fillers)
	assert.Equal(t, []int{0, 1, 2}, fillers)

	// The plan hash: the hex SHA-256 of the canonical JSON of the planned
	// rows in seq order, each with its due time as an offset from the start.
	one := []model.FpRunRequest{{Seq: 1, Layer: LayerL1, SlotRole: model.FpSlotRoleAudited, ProbeId: "tok_a", Round: 1, DueAt: start + 5}}
	sum := sha256.Sum256([]byte(`[{"conditional":false,"due_offset":5,"layer":"l1","probe_id":"tok_a","round":1,"sample_idx":0,"seq":1,"slot_role":"audited","stream":false}]`))
	oneHash, err := AuditPlanHash(one, start)
	require.NoError(t, err)
	assert.Equal(t, hex.EncodeToString(sum[:]), oneHash)
	hash, err := AuditPlanHash(rows, start)
	require.NoError(t, err)
	reversed := slices.Clone(rows)
	slices.Reverse(reversed)
	shifted := slices.Clone(rows)
	for i := range shifted {
		shifted[i].DueAt += 500
	}
	withChild := append(slices.Clone(rows), model.FpRunRequest{ParentSeq: 1, Seq: 1, Layer: LayerLineup, SlotRole: model.FpSlotRoleReference, DueAt: start})
	for name, c := range map[string]struct {
		rows  []model.FpRunRequest
		start int64
	}{
		"reordered": {reversed, start}, "shifted with the start": {shifted, start + 500}, "child rows": {withChild, start},
	} {
		got, err := AuditPlanHash(c.rows, c.start)
		require.NoError(t, err)
		assert.Equal(t, hash, got, name)
	}
	for name, mutate := range map[string]func(r *model.FpRunRequest){
		"seq":         func(r *model.FpRunRequest) { r.Seq = 1000 },
		"layer":       func(r *model.FpRunRequest) { r.Layer += "x" },
		"slot_role":   func(r *model.FpRunRequest) { r.SlotRole = model.FpSlotRoleFiller },
		"probe_id":    func(r *model.FpRunRequest) { r.ProbeId += "x" },
		"round":       func(r *model.FpRunRequest) { r.Round++ },
		"sample_idx":  func(r *model.FpRunRequest) { r.SampleIdx++ },
		"conditional": func(r *model.FpRunRequest) { r.Conditional = !r.Conditional },
		"stream":      func(r *model.FpRunRequest) { r.Stream = !r.Stream },
		"due_at":      func(r *model.FpRunRequest) { r.DueAt++ },
	} {
		changed := slices.Clone(rows)
		mutate(&changed[0])
		got, err := AuditPlanHash(changed, start)
		require.NoError(t, err)
		assert.NotEqual(t, hash, got, name)
	}

	// Refusals.
	for name, c := range map[string]struct {
		mutate func(in *PlanInput)
		r      stats.Rand
	}{
		"no random source":       {func(*PlanInput) {}, nil},
		"negative window":        {func(in *PlanInput) { in.Window = -1 }, stats.NewSeededRand(1)},
		"stream share above 1":   {func(in *PlanInput) { in.StreamShare = 1.5 }, stats.NewSeededRand(1)},
		"stream share NaN":       {func(in *PlanInput) { in.StreamShare = math.NaN() }, stats.NewSeededRand(1)},
		"four L1 rounds":         {func(in *PlanInput) { in.L1Rounds = 4 }, stats.NewSeededRand(1)},
		"too few L1 strings":     {func(in *PlanInput) { in.L1Strings = ids("tok_", 5) }, stats.NewSeededRand(1)},
		"KBF without rounds":     {func(in *PlanInput) { in.KBFRounds = 0 }, stats.NewSeededRand(1)},
		"FC without samples":     {func(in *PlanInput) { in.FCSamples = 0 }, stats.NewSeededRand(1)},
		"only the spare":         {func(in *PlanInput) { in.Lineup = picks[:1] }, stats.NewSeededRand(1)},
		"session asked twice":    {func(in *PlanInput) { in.Lineup = []LineupPick{{"s1", 2}, {"s1", 3}} }, stats.NewSeededRand(1)},
		"first turn":             {func(in *PlanInput) { in.Lineup = []LineupPick{{"s1", 1}, {"s2", 3}} }, stats.NewSeededRand(1)},
		"no session":             {func(in *PlanInput) { in.Lineup = []LineupPick{{"", 2}, {"s2", 3}} }, stats.NewSeededRand(1)},
		"KBF gap cannot be kept": {func(in *PlanInput) { in.Window, in.KBFRounds = 400, 10 }, stats.NewSeededRand(1)},
	} {
		variant := in
		variant.L1Strings = slices.Clone(in.L1Strings)
		c.mutate(&variant)
		_, err := BuildAuditPlan(variant, suite, c.r)
		assert.Error(t, err, name)
	}

	// LINEUP probe ids round-trip; a session id may hold '#'.
	for probeID, want := range map[string]*LineupPick{
		"s1#3": {"s1", 3}, "a#b#2": {"a#b", 2}, "s1": nil, "#3": nil, "s1#0": nil, "s1#x": nil,
	} {
		got, err := ParseLineupProbeID(probeID)
		if want == nil {
			assert.Error(t, err, probeID)
			continue
		}
		require.NoError(t, err, probeID)
		assert.Equal(t, *want, got)
		assert.Equal(t, probeID, got.ProbeID())
	}

	// L0 applies to the method's vendors and source types only.
	for _, c := range []struct {
		vendor, source string
		want           bool
	}{
		{VendorOpenAI, SourceTypeOfficial, true},
		{VendorOpenAI, SourceTypeOpenRouter, false},
		{VendorAnthropic, SourceTypeOfficial, false},
	} {
		assert.Equal(t, c.want, L0Applies(suite.L0, BaselineData{Vendor: c.vendor, SourceType: c.source}), "%v", c)
	}

	// drawAuditStarts keeps the starts of a day apart, by rejection or,
	// when that keeps failing, evenly spaced.
	evenly := make([]int64, 10)
	for i := range evenly {
		evenly[i] = int64(i) * 12_600
	}
	for _, c := range []struct {
		n           int
		lo, hi, sep int64
		want        []int64
	}{
		{3, 0, 46_500, 12_600, nil},
		{10, 0, 10*12_600 - 1, 12_600, evenly},
		{1, 100, 100, 12_600, []int64{100}},
	} {
		starts := drawAuditStarts(c.n, c.lo, c.hi, c.sep, stats.NewSeededRand(5))
		require.Len(t, starts, c.n, "%v", c)
		for i, s := range starts {
			assert.True(t, s >= c.lo && s <= c.hi, "%v: %d", c, s)
			if i > 0 {
				assert.GreaterOrEqual(t, s-starts[i-1], c.sep, "%v", c)
			}
		}
		if c.want != nil {
			assert.Equal(t, c.want, starts)
		}
	}
	assert.Nil(t, drawAuditStarts(0, 0, 100, 10, stats.NewSeededRand(5)))
	assert.Nil(t, drawAuditStarts(2, 100, 0, 10, stats.NewSeededRand(5)))
}

// TestAuditSeedAndStreams checks the public seed of an audit (dr §6.4): its
// derivation written out, its independence of the batch order, what changes
// it, its stored form, and the labelled streams derived from it.
func TestAuditSeedAndStreams(t *testing.T) {
	roots := []string{"bb01", "aa02"}
	seed := AuditSeed(42, roots, 1_800_000_000)
	var message []byte
	message = append(message, "fp-audit-seed-v1|"...)
	message = binary.BigEndian.AppendUint64(message, 42)
	message = append(message, "|aa02,bb01|"...)
	message = binary.BigEndian.AppendUint64(message, 1_800_000_000)
	sum := sha256.Sum256(message)
	assert.Equal(t, binary.BigEndian.Uint64(sum[:8]), seed)
	assert.Equal(t, "84e15640364f0a85", FormatAuditSeed(seed))
	assert.Equal(t, []string{"bb01", "aa02"}, roots, "the caller's roots are not reordered")
	assert.Equal(t, seed, AuditSeed(42, []string{"aa02", "bb01"}, 1_800_000_000), "the batch order does not matter")
	for name, other := range map[string]uint64{
		"run":          AuditSeed(43, roots, 1_800_000_000),
		"root":         AuditSeed(42, []string{"bb01", "aa03"}, 1_800_000_000),
		"window start": AuditSeed(42, roots, 1_800_000_001),
		"no roots":     AuditSeed(42, nil, 1_800_000_000),
	} {
		assert.NotEqual(t, seed, other, name)
	}
	assert.Equal(t, "00000000000000ff", FormatAuditSeed(0xff))
	suite := DefaultAuditSuite()
	assert.Contains(t, suite.Seed, `"fp-audit-seed-v1|"`, "the method states the seed domain")
	assert.Contains(t, suite.Seed, `"fp-audit-stream-v1|"`)

	// A stream is NewSeededRand of the first 8 bytes of SHA-256 over the
	// stream domain, the seed, "|", the label, "|" and the index.
	draws := func(r *rand.Rand) []uint64 {
		out := make([]uint64, 4)
		for i := range out {
			out[i] = r.Uint64()
		}
		return out
	}
	message = append([]byte("fp-audit-stream-v1|"), binary.BigEndian.AppendUint64(nil, seed)...)
	message = append(message, "|lineup|"...)
	message = binary.BigEndian.AppendUint64(message, 1)
	sum = sha256.Sum256(message)
	lineup1 := draws(AuditStream(seed, "lineup", 1))
	assert.Equal(t, draws(stats.NewSeededRand(binary.BigEndian.Uint64(sum[:8]))), lineup1)
	assert.Equal(t, lineup1, draws(AuditStream(seed, "lineup", 1)), "a stream is reproducible")
	for name, other := range map[string][]uint64{
		"index": draws(AuditStream(seed, "lineup", 0)),
		"label": draws(AuditStream(seed, "mix", 1)),
		"seed":  draws(AuditStream(seed+1, "lineup", 1)),
	} {
		assert.NotEqual(t, lineup1, other, name)
	}

	// Schedules, picks and draws use crypto/rand instead: two draws of the
	// secret source differ.
	secret := newSecretRand()
	assert.NotEqual(t, secret.Uint64(), secret.Uint64())
}

// TestAuditValidity checks when an audit answer counts (dr §7) and what
// follows a failed request (dr §6.6): the validity rules of each layer, the
// usage states, the retry, failure and stop decisions with their deadlines,
// the 429 pause, the stop notices, the usage consistency rule, the request
// of each layer, the L0 outcome by mode, and that an upstream body never
// reaches what the runner stores.
func TestAuditValidity(t *testing.T) {
	suite := DefaultAuditSuite()
	answer := func(text, finish string, in, out *int) ProbeResponse {
		return ProbeResponse{Status: 200, Text: text, FinishReason: finish, Usage: ProbeUsage{Input: in, Output: out}}
	}
	zeroed := func(stream bool, text string) ProbeResponse {
		resp := answer(text, FinishStop, new(0), new(0))
		NormalizeRelayedUsage(&resp, stream)
		return resp
	}

	// L1: valid only with a required finish reason and positive counts;
	// invalid samples are retried.
	for name, c := range map[string]struct {
		resp ProbeResponse
		err  error
		want AuditAnswer
	}{
		"valid":               {answer("  7 ", FinishStop, new(5), new(3)), nil, AuditAnswer{Text: "7"}},
		"cut at the limit":    {answer("7", FinishLength, new(5), new(3)), nil, AuditAnswer{Invalid: AnswerInvalidFinishLength, Retry: true}},
		"unknown finish":      {answer("7", "", new(5), new(3)), nil, AuditAnswer{Invalid: AuditInvalidFinish, Retry: true}},
		"0/0 usage":           {answer("7", FinishStop, new(0), new(0)), nil, AuditAnswer{Invalid: AuditInvalidUsage, Retry: true}},
		"relayed 0/0 cleared": {zeroed(false, "7"), nil, AuditAnswer{Invalid: AuditInvalidUsage, Retry: true}},
		"no usage":            {answer("7", FinishStop, nil, nil), nil, AuditAnswer{Invalid: AuditInvalidUsage, Retry: true}},
		"no output count":     {answer("7", FinishStop, new(5), nil), nil, AuditAnswer{Invalid: AuditInvalidUsage, Retry: true}},
		"request error":       {ProbeResponse{}, errors.New("reset"), AuditAnswer{Invalid: AnswerInvalidError, Retry: true}},
		"status":              {ProbeResponse{Status: 502}, nil, AuditAnswer{Invalid: AnswerInvalidStatus, Retry: true}},
		"empty":               {answer(" ", FinishStop, new(5), new(1)), nil, AuditAnswer{Invalid: AnswerInvalidEmpty, Retry: true}},
	} {
		assert.Equal(t, c.want, ReadL1Answer(c.resp, c.err, suite.L1), name)
	}

	// Usage states: a streamed 0/0 with text is cleared to zeroed, one
	// without text keeps its zeros (and the consistency rule skips both).
	streamedZero := zeroed(true, "Hello there")
	emptyStream := zeroed(true, " ")
	for name, c := range map[string]struct {
		resp ProbeResponse
		err  error
		want string
	}{
		"no response":            {ProbeResponse{}, errors.New("dial"), model.FpUsageNone},
		"streamed 0/0 with text": {streamedZero, nil, model.FpUsageZeroed},
		"streamed 0/0 no text":   {emptyStream, nil, model.FpUsageReported},
		"missing":                {answer("x", FinishStop, nil, nil), nil, model.FpUsageMissing},
		"reported":               {answer("x", FinishStop, new(3), new(2)), nil, model.FpUsageReported},
		"error status":           {ProbeResponse{Status: 500}, nil, model.FpUsageMissing},
	} {
		assert.Equal(t, c.want, UsageStateOf(c.resp, c.err), name)
	}

	// KBF: an answer must parse in the item's committed domain; an answer
	// that does not is final, never retried.
	item := kbfTestItems(t, 1)[0]
	for name, c := range map[string]struct {
		text, finish string
		invalid      string
		match        bool
	}{
		"match":      {"20", FinishStop, "", true},
		"no match":   {"22", FinishStop, "", false},
		"prose":      {"It has about twenty of them, I think.", FinishStop, "parse", false},
		"fraction":   {"46.5", FinishStop, probe.ReasonNotInteger, false},
		"empty":      {"", FinishStop, AnswerInvalidEmpty, false},
		"cut answer": {"20", FinishLength, AnswerInvalidFinishLength, false},
	} {
		got := ReadKBFAnswer(answer(c.text, c.finish, new(5), new(1)), nil, item)
		assert.False(t, got.Retry, name)
		assert.Equal(t, c.match, got.Match, name)
		switch c.invalid {
		case "":
			assert.Empty(t, got.Invalid, name)
			assert.Equal(t, c.text, got.Text, name)
		case "parse":
			assert.NotEmpty(t, got.Invalid, name)
			assert.Empty(t, got.Text, name)
		default:
			assert.Equal(t, c.invalid, got.Invalid, name)
		}
	}

	// FC: an empty answer is invalid, never the other category.
	question := probe.FCQuestion{ID: "q1", Prompt: "Pick a colour. One word only.", Categories: []string{"red", "blue"}, Separate: 1}
	for name, c := range map[string]struct {
		resp ProbeResponse
		want AuditAnswer
	}{
		"category":  {answer(" Red. ", FinishStop, nil, nil), AuditAnswer{Text: "Red.", Category: "red"}},
		"other":     {answer("Violet", FinishStop, nil, nil), AuditAnswer{Text: "Violet", Category: probe.FCOther}},
		"blank":     {answer("   ", FinishStop, nil, nil), AuditAnswer{Invalid: AnswerInvalidEmpty}},
		"cut":       {answer("Red", FinishLength, nil, nil), AuditAnswer{Invalid: AnswerInvalidFinishLength}},
		"filtered":  {answer("Red", FinishContentFilter, nil, nil), AuditAnswer{Invalid: AnswerInvalidFinishContentFilter}},
		"2xx error": {ProbeResponse{Status: 200, Text: "Red", Error: &UpstreamError{Status: 200}}, AuditAnswer{Invalid: AnswerInvalidError}},
	} {
		assert.Equal(t, c.want, ReadFCAnswer(c.resp, nil, question), name)
	}
	assert.Equal(t, AuditAnswer{Invalid: AnswerInvalidEmpty}, ReadLineupAnswer(answer("", FinishStop, nil, nil), nil), "an empty reply is invalid, not dissimilar")
	assert.Equal(t, AuditAnswer{Text: "Sure."}, ReadLineupAnswer(answer("Sure.", FinishStop, nil, nil), nil))

	// What follows an attempt: retries back off by 30·2^attempts s plus
	// jitter (at most 60 s) and never pass the layer deadline.
	const now, deadline = int64(10_000), int64(20_000)
	for name, c := range map[string]struct {
		class       FailureClass
		status      int
		attempts    int
		now, jitter int64
		want        SlotOutcome
	}{
		"answer":            {FailureNone, 200, 1, now, 7, SlotOutcome{Action: SlotRecord}},
		"transport":         {FailureTransport, 0, 1, now, 7, SlotOutcome{Action: SlotRetry, Class: FailureTransport, DueAt: now + 60 + 7}},
		"429":               {FailureRateLimited, 429, 2, now, 7, SlotOutcome{Action: SlotRetry, Class: FailureRateLimited, DueAt: now + 120 + 7}},
		"incomplete":        {FailureIncomplete, 200, 1, now, 0, SlotOutcome{Action: SlotRetry, Class: FailureIncomplete, DueAt: now + 60}},
		"jitter capped":     {FailureTransport, 0, 1, now, 500, SlotOutcome{Action: SlotRetry, Class: FailureTransport, DueAt: now + 60 + 60}},
		"negative jitter":   {FailureTransport, 0, 1, now, -5, SlotOutcome{Action: SlotRetry, Class: FailureTransport, DueAt: now + 60}},
		"clipped":           {FailureTransport, 0, 2, deadline - 10, 7, SlotOutcome{Action: SlotRetry, Class: FailureTransport, DueAt: deadline}},
		"out of attempts":   {FailureTransport, 0, 3, now, 7, SlotOutcome{Action: SlotFail, Class: FailureTransport}},
		"past the deadline": {FailureRateLimited, 429, 1, deadline, 7, SlotOutcome{Action: SlotFail, Class: FailureRateLimited}},
		"5xx":               {FailureUpstream, 503, 1, now, 7, SlotOutcome{Action: SlotRetry, Class: FailureUpstream, DueAt: now + 60 + 7}},
		"relayed 4xx":       {FailureUpstream, 400, 1, now, 7, SlotOutcome{Action: SlotFail, Class: FailureUpstream}},
		"error envelope":    {FailureUpstream, 200, 1, now, 7, SlotOutcome{Action: SlotFail, Class: FailureUpstream}},
		"401":               {FailureUnauthorized, 401, 1, now, 7, SlotOutcome{Action: SlotStop, Class: FailureUnauthorized, Stop: AuditStopAccountUnauthorized, Notice: NoticeAuditAccountUnauthorized}},
		"unfunded":          {FailureUnfunded, 402, 1, now, 7, SlotOutcome{Action: SlotStop, Class: FailureUnfunded, Stop: AuditStopAccountUnfunded, Notice: NoticeAuditAccountUnfunded}},
		"redirect":          {FailureRedirect, 302, 1, now, 7, SlotOutcome{Action: SlotStop, Class: FailureRedirect, Stop: AuditStopOriginRedirect, Notice: NoticeE2EOriginRedirect}},
		"network refused":   {FailureNetworkRefused, 0, 1, now, 7, SlotOutcome{Action: SlotStop, Class: FailureNetworkRefused, Stop: AuditStopNetworkRefused, Notice: NoticeE2ENetworkRefused}},
		"forbidden":         {FailureForbidden, 403, 1, now, 7, SlotOutcome{Action: SlotStop, Class: FailureForbidden, Stop: AuditStopStopped, Notice: NoticeAuditStopped}},
		"model unavailable": {FailureModelUnavailable, 404, 1, now, 7, SlotOutcome{Action: SlotStop, Class: FailureModelUnavailable, Stop: AuditStopModelUnavailable, Notice: NoticeModelUnavailable}},
		"unknown class":     {FailureClass("other"), 0, 1, now, 7, SlotOutcome{Action: SlotFail, Class: FailureClass("other")}},
	} {
		assert.Equal(t, c.want, ClassifySlotOutcome(c.class, c.status, c.attempts, suite.Schedule.MaxAttempts, c.now, deadline, c.jitter), name)
	}
	assert.Equal(t, SlotOutcome{Action: SlotRetry, DueAt: now + 60 + 7}, RetryInvalidAnswer(1, 3, now, deadline, 7), "an invalid L1 sample is retried")
	assert.Equal(t, SlotOutcome{Action: SlotFail}, RetryInvalidAnswer(3, 3, now, deadline, 7))

	// Layer deadlines: an L1 round's window end plus 10 minutes, a LINEUP
	// turn 300 s after its first send, else the window end.
	for name, c := range map[string]struct {
		row       model.FpRunRequest
		firstSent int64
		want      int64
	}{
		"L1 round 1":       {model.FpRunRequest{Layer: LayerL1, Round: 1}, 0, 1_000 + 600},
		"L1 round 2":       {model.FpRunRequest{Layer: LayerL1, Round: 2}, 0, 5_500 + 600},
		"L1 round 3":       {model.FpRunRequest{Layer: LayerL1, Round: 3}, 0, 10_000 + 600},
		"L1 without round": {model.FpRunRequest{Layer: LayerL1}, 0, 10_000},
		"LINEUP sent":      {model.FpRunRequest{Layer: LayerLineup}, 2_000, 2_300},
		"LINEUP not sent":  {model.FpRunRequest{Layer: LayerLineup}, 0, 10_000},
		"KBF":              {model.FpRunRequest{Layer: LayerKBF, Round: 1}, 0, 10_000},
	} {
		assert.Equal(t, c.want, SlotDeadline(c.row, 0, 10_000, suite, c.firstSent), name)
	}

	// Ten 429 answers within five minutes pause the run for five minutes.
	recent := func(n int, from int64) []int64 {
		times := make([]int64, n)
		for i := range times {
			times[i] = from + int64(i)
		}
		return times
	}
	assert.Equal(t, now+300, RateLimitPause(recent(10, now-100), now))
	assert.Zero(t, RateLimitPause(recent(9, now-100), now))
	assert.Equal(t, now+300, RateLimitPause(recent(10, now-299), now))
	assert.Zero(t, RateLimitPause(recent(10, now-300), now), "a 429 exactly five minutes old no longer counts")
	assert.Zero(t, RateLimitPause(recent(10, now+1), now), "later 429 answers do not count")

	// Stop notices: each in a form NotifyRoot accepts.
	previous := configuredDeps.Load()
	t.Cleanup(func() { configuredDeps.Store(previous) })
	Configure(Deps{})
	run := &model.FpRun{Id: 81, ModelKey: "vendor/model-a"}
	detail := StopDetail{Account: 5, Origin: "https://api.example.com:8443", Group: "vip", Field: "token_key"}
	for _, c := range []struct {
		stop    string
		detail  StopDetail
		kind    string
		subject string
		params  map[string]any
	}{
		{AuditStopAccountUnauthorized, detail, NoticeAuditAccountUnauthorized, "account:5", map[string]any{"Id": int64(5)}},
		{AuditStopAccountUnfunded, detail, NoticeAuditAccountUnfunded, "account:5", map[string]any{"Id": int64(5)}},
		{AuditStopAccountKeyUnreadable, detail, NoticeAuditAccountKeyUnreadable, "account:5", map[string]any{"Id": int64(5)}},
		{AuditStopAccountTampered, detail, NoticeAuditAccountTampered, "account:5", map[string]any{"Id": int64(5), "Field": "token_key"}},
		{AuditStopReferenceGroupLeak, detail, NoticeReferenceGroupLeak, "group:vip", map[string]any{"Group": "vip", "Run": int64(81)}},
		{AuditStopReferenceGroupLeak, StopDetail{Reference: 11}, NoticeReferenceGroupLeak, "reference:11", map[string]any{"Reference": int64(11), "Run": int64(81)}},
		{AuditStopOriginRedirect, detail, NoticeE2EOriginRedirect, "origin:api.example.com", map[string]any{"Host": "api.example.com"}},
		{AuditStopNetworkRefused, StopDetail{Origin: "api.example.com"}, NoticeE2ENetworkRefused, "origin:api.example.com", map[string]any{"Host": "api.example.com"}},
		{AuditStopStopped, detail, NoticeAuditStopped, "model:vendor/model-a", map[string]any{"Model": "vendor/model-a", "Run": int64(81), "Reason": string(FailureForbidden)}},
		{AuditStopStopped, StopDetail{Reason: "group_check"}, NoticeAuditStopped, "model:vendor/model-a", map[string]any{"Model": "vendor/model-a", "Run": int64(81), "Reason": "group_check"}},
		{AuditStopModelUnavailable, detail, NoticeModelUnavailable, "model:vendor/model-a", map[string]any{"Model": "vendor/model-a", "Group": "vip"}},
	} {
		kind, subject, params, ok := RunStopNotice(c.stop, run, c.detail)
		require.True(t, ok, c.stop)
		assert.Equal(t, [2]string{c.kind, c.subject}, [2]string{kind, subject}, c.stop)
		assert.Equal(t, c.params, params, c.stop)
		_, err := NotifyRoot(kind, subject, params)
		assert.NoError(t, err, "%s: the notice table accepts the notice", c.stop)
	}
	for _, stop := range []string{AuditStopCancelled, AuditStopBudgetExhausted, AuditStopInternalError, AuditStopInterrupted} {
		_, _, _, ok := RunStopNotice(stop, run, detail)
		assert.False(t, ok, stop)
	}

	// An upstream body echoing a marker reaches no answer, outcome or notice.
	const marker = "MARKER-5f2a9c"
	echoes := []ProbeResponse{
		{Status: 400, Text: marker, Body: []byte(`{"error":{"message":"` + marker + `"}}`), Error: &UpstreamError{Status: 400, Message: marker, Raw: marker}},
		{Status: 200, Text: marker, FinishReason: FinishLength, Body: []byte(marker)},
		{Status: 200, Text: marker, FinishReason: FinishStop, Error: &UpstreamError{Status: 200, Message: marker}},
	}
	for i, resp := range echoes {
		for _, got := range []any{ReadL1Answer(resp, nil, suite.L1), ReadKBFAnswer(resp, nil, item), ReadFCAnswer(resp, nil, question),
			ReadLineupAnswer(resp, nil), ClassifySlotOutcome(FailureUpstream, resp.Status, 1, 3, now, deadline, 0), UsageStateOf(resp, nil)} {
			assert.NotContains(t, testJSON(t, got), marker, "response %d: %T", i, got)
		}
	}
	_, _, params, _ := RunStopNotice(AuditStopStopped, run, StopDetail{Reason: string(FailureForbidden)})
	assert.NotContains(t, testJSON(t, params), marker)

	// The usage consistency rule.
	words := func(text string) (int, bool) {
		if text == "inexact" {
			return 0, false
		}
		return len(strings.Fields(text)), true
	}
	reasoningModel := L3TokenStats{Samples: 30, ReasoningReported: 30, ReasoningNonzero: 30}
	plainModel := L3TokenStats{Samples: 30, ReasoningReported: 30}
	sample := func(output int, reasoning *int, text string) UsageSample {
		return UsageSample{Valid: true, UsageState: model.FpUsageReported, Usage: ProbeUsage{Input: new(9), Output: &output, Reasoning: reasoning}, Text: text}
	}
	consistent := func(n int) []UsageSample {
		out := make([]UsageSample, n)
		for i := range out {
			out[i] = sample(2+4, new(4), "two words")
		}
		return out
	}
	withMismatches := func(n, bad, by int) []UsageSample {
		out := consistent(n)
		for i := range bad {
			out[i] = sample(2+4+by, new(4), "two words")
		}
		return out
	}
	rule := suite.Purity
	for name, c := range map[string]struct {
		samples   []UsageSample
		framed    bool
		count     func(string) (int, bool)
		reasoning L3TokenStats
		want      UsageConsistency
	}{
		"no framing":       {consistent(20), false, words, reasoningModel, UsageConsistency{Off: true, Note: "usage_inconsistent_off: framing"}},
		"no counter":       {consistent(20), true, nil, reasoningModel, UsageConsistency{Off: true, Note: "usage_inconsistent_off: framing"}},
		"consistent":       {consistent(20), true, words, reasoningModel, UsageConsistency{Eligible: 20}},
		"within tolerance": {withMismatches(20, 20, 3), true, words, reasoningModel, UsageConsistency{Eligible: 20}},
		"a fifth mismatch": {withMismatches(20, 4, 4), true, words, reasoningModel, UsageConsistency{Eligible: 20, Mismatched: 4, Raised: true}},
		"fewer mismatch":   {withMismatches(20, 3, 4), true, words, reasoningModel, UsageConsistency{Eligible: 20, Mismatched: 3}},
		"too few answers":  {withMismatches(19, 19, 9), true, words, reasoningModel, UsageConsistency{Eligible: 19, Mismatched: 19}},
		"skipped answers": {append(consistent(1),
			UsageSample{Valid: false, UsageState: model.FpUsageReported, Usage: ProbeUsage{Output: new(99), Reasoning: new(0)}, Text: "x"},
			UsageSample{Valid: true, UsageState: model.FpUsageZeroed, Text: "x"},
			UsageSample{Valid: true, UsageState: model.FpUsageReported, Usage: ProbeUsage{Input: new(9)}, Text: "x"},
			UsageSample{Valid: true, UsageState: model.FpUsageReported, Usage: ProbeUsage{Input: new(0), Output: new(0)}, Text: "x"},
			sample(99, new(0), "inexact"),
			sample(99, nil, "reasoning not reported"),
		), true, words, reasoningModel, UsageConsistency{Eligible: 1}},
		"non-reasoning baseline": {[]UsageSample{sample(2, nil, "two words"), sample(9, nil, "two words")}, true, words, plainModel,
			UsageConsistency{Eligible: 2, Mismatched: 1}},
	} {
		assert.Equal(t, c.want, CheckUsageConsistency(c.samples, c.framed, c.count, c.reasoning, rule), name)
	}

	// The requests of each layer (dr §7.0-§7.5).
	baseline := BaselineData{ModelKey: "model-a", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, Protocol: ProtocolOpenAIChat,
		Profile: DefaultReferenceProfile(VendorOpenAI, SourceTypeOfficial, false)}
	target := &model.FpAuditTarget{ModelKey: "model-a", PublicName: "public-a", AuditProtocol: string(ProtocolOpenAIResponses)}
	spec := AuditedSpec(baseline, target)
	limits := baseline.Profile.Limits
	assert.Equal(t, [3]any{ProtocolOpenAIResponses, ProtocolOpenAIChat, "public-a"}, [3]any{spec.Protocol, spec.L1Protocol, spec.Model})
	assert.Equal(t, baseline.Profile.Audit, spec.Params, "the baseline's audit parameters")
	ref := ReferenceSpec(baseline)
	assert.Equal(t, [2]any{ProtocolOpenAIChat, baseline.Profile.RequestModel("model-a")}, [2]any{ref.Protocol, ref.Model})

	l1, err := L1Request(spec, suite, probe.L1Strings[0])
	require.NoError(t, err)
	assert.Equal(t, ProbeRequest{Protocol: ProtocolOpenAIChat, Model: "public-a", Messages: []ProbeMessage{{Role: RoleUser, Content: probe.L1Strings[0].Text}},
		MaxTokens: limits.FC, Params: spec.Params}, l1, "L1: the string alone in the baseline protocol, never streamed")
	kbfReq, err := KBFRequest(spec, suite, item, true)
	require.NoError(t, err)
	assert.Equal(t, [2]any{ProtocolOpenAIResponses, true}, [2]any{kbfReq.Protocol, kbfReq.Stream})
	assert.Equal(t, []ProbeMessage{{Role: RoleUser, Content: probe.RenderKBFQuestion(mustDomain(t, "chromosome_2n"), item.Subject)}}, kbfReq.Messages,
		"an audit asks a KBF item exactly as registration did")
	assert.Equal(t, limits.KBF, kbfReq.MaxTokens)
	fcReq, err := FCRequest(spec, suite, question, false)
	require.NoError(t, err)
	assert.Equal(t, [3]any{question.Prompt, limits.FC, false}, [3]any{fcReq.Messages[0].Content, fcReq.MaxTokens, fcReq.Stream})
	session := lineupTestSessions(1)[0]
	lineupReq, err := LineupRequest(ReferenceSpec(baseline), suite, session, 3, false)
	require.NoError(t, err)
	assert.Equal(t, []ProbeMessage{
		{Role: RoleUser, Content: session.Turns[0].User}, {Role: RoleAssistant, Content: session.Turns[0].Assistant},
		{Role: RoleUser, Content: session.Turns[1].User}, {Role: RoleAssistant, Content: session.Turns[1].Assistant},
		{Role: RoleUser, Content: session.Turns[2].User},
	}, lineupReq.Messages)
	assert.Equal(t, [2]any{limits.Lineup, ref.Model}, [2]any{lineupReq.MaxTokens, lineupReq.Model})
	for _, turn := range []int{1, 5} {
		_, err := LineupRequest(spec, suite, session, turn, false)
		assert.Error(t, err, "turn %d", turn)
	}
	mint := L0MintRequest(spec, "medium", "n0nce")
	assert.Equal(t, [4]any{ProtocolOpenAIResponses, "public-a", "medium", l0MintMaxTokens},
		[4]any{mint.Protocol, mint.Model, mint.Params.ReasoningEffort, mint.MaxTokens})
	assert.Contains(t, mint.Messages[0].Content, "n0nce", "every mint carries a fresh nonce")
	assert.Len(t, mint.Tools, 1)
	disguised := suite
	disguised.Rendering = "disguise_v1"
	for name, build := range map[string]func() error{
		"l1":     func() error { _, err := L1Request(spec, disguised, probe.L1Strings[0]); return err },
		"kbf":    func() error { _, err := KBFRequest(spec, disguised, item, false); return err },
		"fc":     func() error { _, err := FCRequest(spec, disguised, question, false); return err },
		"lineup": func() error { _, err := LineupRequest(spec, disguised, session, 2, false); return err },
	} {
		assert.Error(t, build(), "%s: only bare_v2 renders until the disguise is decided", name)
	}

	// L0 outcomes by mode.
	for _, c := range []struct {
		verdict            probe.L0Verdict
		mode               string
		hard, flag, detail string
	}{
		{probe.L0Failed, AuditModeHard, judge.HardL0Failed, "", ""},
		{probe.L0Mismatch, AuditModeHard, judge.HardL0Mismatch, "", ""},
		{probe.L0Failed, AuditModeFlagOnly, "", "l0_failed", "forged"},
		{probe.L0Mismatch, AuditModeFlagOnly, "", "l0_mismatch", "forged"},
		{probe.L0Unavailable, AuditModeHard, "", "signature_unavailable", "unavailable"},
		{probe.L0SignatureMissing, AuditModeFlagOnly, "", "signature_unavailable", "signature_missing"},
		{probe.L0SignatureDropped, AuditModeFlagOnly, "", "signature_unavailable", "signature_dropped"},
		{probe.L0RequestModified, AuditModeHard, "", "", ""},
		{probe.L0Verified, AuditModeHard, "", "", ""},
	} {
		hard, flag, detail := L0Outcome(c.verdict, "forged", c.mode)
		assert.Equal(t, [3]string{c.hard, c.flag, c.detail}, [3]string{hard, flag, detail}, "%s %s", c.verdict, c.mode)
	}
}

// TestBudgetLedger checks the budget ledger of the audits (dr §16) on the
// configured database: admission in its pausing order (channel diagnosis
// first, then e2e audits; a confirm always, with an overdraft notice), the
// reference pool (drift postponed, an e2e audit's reference part dropped),
// concurrent admissions that never pass the cap, the per-request guard and
// its extensions, settlement into the start's UTC day even after midnight,
// idempotent and transactional, USD recorded but not enforced, and the
// estimates a reservation comes from.
func TestBudgetLedger(t *testing.T) {
	useTestDatabase(t)
	setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "1000", "daily_reference_token_budget": "400",
		"confirm_reserve_share": "0.25", "budget_reserve_factor": "1.5"})
	previous := configuredDeps.Load()
	t.Cleanup(func() { configuredDeps.Store(previous) })
	var clock atomic.Int64
	clock.Store(1_800_000_000)
	Configure(Deps{Now: func() time.Time { return time.Unix(clock.Load(), 0) },
		NotifyRoot: func(string, func(string) (string, string)) int { return 1 }})
	day0 := BudgetDayStart(1_800_000_000)
	require.Equal(t, int64(0), day0%86400)

	newRun := func(kind string, startedAt int64) *model.FpRun {
		run := &model.FpRun{Kind: kind, Path: model.FpPathE2E, ModelKey: "model-a", Status: model.FpRunStatusRunning,
			StartedAt: startedAt, LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpRun(run))
		return run
	}
	tokens := func(expected, worst int64) RunEstimate {
		return RunEstimate{Expected: Amount{Tokens: expected}, Worst: Amount{Tokens: worst}}
	}
	admit := func(run *model.FpRun, est RunEstimate) Admission {
		var adm Admission
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			adm, err = AdmitRun(tx, run, est)
			return err
		}))
		return adm
	}
	pool := func(day int64, name string) model.FpBudgetDay {
		rows, err := model.ListFpBudgetDays(day, day)
		require.NoError(t, err)
		for _, row := range rows {
			if row.Pool == name {
				return row
			}
		}
		return model.FpBudgetDay{}
	}
	stored := func(run *model.FpRun) *model.FpRun {
		row, err := model.GetFpRun(run.Id)
		require.NoError(t, err)
		return row
	}

	// The e2e pool of day 0: cap 1000 tokens, 750 usable outside the
	// confirm reserve.
	at := day0 + 3600
	e2e := newRun(model.FpRunKindE2E, at)
	adm := admit(e2e, tokens(400, 1000))
	assert.Equal(t, Admission{Admitted: true, RefAdmitted: true, Reserved: Amount{Tokens: 600}, DayStart: day0, Line: model.FpBudgetLineE2E}, adm,
		"min(worst, 1.5 × expected) is reserved")
	row := stored(e2e)
	assert.Equal(t, [3]any{day0, model.FpBudgetLineE2E, int64(600)}, [3]any{row.BudgetDay, row.BudgetLine, row.ReservedTokens})
	refused := newRun(model.FpRunKindE2E, at)
	assert.False(t, admit(refused, tokens(200, 300)).Admitted, "600 + 300 passes the usable 750")
	row = stored(refused)
	assert.Equal(t, [2]any{"", int64(0)}, [2]any{row.BudgetLine, row.ReservedTokens}, "a refused run reserves nothing")
	channel := newRun(model.FpRunKindChannel, at)
	ahead := tokens(60, 100)
	ahead.Ahead = Amount{Tokens: 100}
	assert.False(t, admit(channel, ahead).Admitted, "channel diagnosis leaves room for the day's pending audits")
	assert.True(t, admit(channel, tokens(60, 100)).Admitted)
	assert.Equal(t, int64(690), pool(day0, model.FpBudgetPoolE2E).ReservedTokens)
	confirm := newRun(model.FpRunKindConfirm, at)
	adm = admit(confirm, tokens(300, 400))
	assert.True(t, adm.Admitted, "a confirm is always admitted")
	assert.Equal(t, Amount{Tokens: 90}, adm.Overdraft, "690 + 400 is 90 over the whole cap")
	require.NoError(t, NotifyBudgetOverdraft(adm))
	var notices []model.FpAdminNotice
	require.NoError(t, model.DB.Find(&notices).Error)
	require.Len(t, notices, 1)
	assert.Equal(t, [2]string{NoticeBudgetConfirmOverdraft, "budget:e2e:" + BudgetDayName(day0)}, [2]string{notices[0].Kind, notices[0].Subject})
	assert.JSONEq(t, `{"Pool":"e2e","Day":"`+BudgetDayName(day0)+`","Tokens":90}`, notices[0].LastDetail)
	assert.Equal(t, int64(1090), pool(day0, model.FpBudgetPoolE2E).ReservedTokens)
	require.NoError(t, NotifyBudgetOverdraft(Admission{DayStart: day0 + 86400}), "no overdraft, no notice")
	require.NoError(t, model.DB.Find(&notices).Error)
	assert.Len(t, notices, 1)

	// The reference pool of day 0: cap 400. A drift check reserves only
	// there and is postponed when it does not fit.
	driftEst := RunEstimate{RefExpected: Amount{Tokens: 200}, RefWorst: Amount{Tokens: 250}}
	drift := newRun(model.FpRunKindDrift, at)
	adm = admit(drift, driftEst)
	assert.Equal(t, Admission{Admitted: true, RefAdmitted: true, RefReserved: Amount{Tokens: 250}, DayStart: day0, Line: model.FpBudgetLineDrift}, adm)
	assert.Equal(t, int64(1090), pool(day0, model.FpBudgetPoolE2E).ReservedTokens, "a drift check reserves nothing of the e2e pool")
	assert.False(t, admit(newRun(model.FpRunKindDrift, at), driftEst).Admitted, "a drift check is postponed")
	assert.Equal(t, int64(250), pool(day0, model.FpBudgetPoolReference).ReservedTokens)

	// Day 1: an e2e audit's reference part leaves room for the drift checks
	// due; when refused, the audit starts without it.
	day1 := day0 + 86400
	withRef := func(refAhead int64) RunEstimate {
		est := tokens(100, 200)
		est.RefExpected, est.RefWorst, est.RefAhead = Amount{Tokens: 100}, Amount{Tokens: 300}, Amount{Tokens: refAhead}
		return est
	}
	adm = admit(newRun(model.FpRunKindE2E, day1+60), withRef(100))
	assert.Equal(t, [3]any{true, true, Amount{Tokens: 150}}, [3]any{adm.Admitted, adm.RefAdmitted, adm.RefReserved})
	partial := newRun(model.FpRunKindE2E, day1+60)
	partialEst := withRef(150)
	partialEst.NoRefExpected, partialEst.NoRefWorst = Amount{Tokens: 60}, Amount{Tokens: 100}
	adm = admit(partial, partialEst)
	assert.Equal(t, [4]any{true, false, Amount{Tokens: 90}, Amount{}}, [4]any{adm.Admitted, adm.RefAdmitted, adm.Reserved, adm.RefReserved},
		"150 + 150 + 150 passes 400; the e2e part is reserved without the slots that need the reference")
	assert.Equal(t, [2]int64{90, 0}, [2]int64{stored(partial).ReservedTokens, stored(partial).RefReservedTokens})
	assert.Equal(t, int64(240), pool(day1, model.FpBudgetPoolE2E).ReservedTokens)
	adm = admit(newRun(model.FpRunKindConfirm, day1+60), RunEstimate{RefExpected: Amount{Tokens: 300}, RefWorst: Amount{Tokens: 400}})
	assert.True(t, adm.RefAdmitted, "a confirm's reference part is always admitted")
	assert.Equal(t, int64(550), pool(day1, model.FpBudgetPoolReference).ReservedTokens)

	// USD is recorded on every reservation but not enforced: the caps are
	// tokens only until pending decision 4, whose setting names are refused.
	usd := newRun(model.FpRunKindE2E, day1+60)
	adm = admit(usd, RunEstimate{Expected: Amount{Tokens: 10, USD: 50}, Worst: Amount{Tokens: 20, USD: 100}})
	assert.True(t, adm.Admitted)
	assert.Equal(t, Amount{Tokens: 15, USD: 75}, adm.Reserved)
	assert.InDelta(t, 75.0, pool(day1, model.FpBudgetPoolE2E).ReservedUsd, 1e-9)
	assert.InDelta(t, 75.0, stored(usd).ReservedUsd, 1e-9)
	caps := CurrentBudgetCaps(operation_setting.GetFingerprintSetting())
	assert.Equal(t, BudgetCaps{E2E: Amount{Tokens: 1000}, Reference: Amount{Tokens: 400}}, caps)
	for _, c := range []struct {
		spent, reserved, x, cap Amount
		scale                   float64
		want                    bool
	}{
		{Amount{}, Amount{}, Amount{Tokens: 750, USD: 1e6}, Amount{Tokens: 1000}, 0.75, true},
		{Amount{}, Amount{}, Amount{Tokens: 751}, Amount{Tokens: 1000}, 0.75, false},
		{Amount{USD: 0.5}, Amount{}, Amount{USD: 0.5}, Amount{USD: 1}, 1, true},
		{Amount{USD: 0.5}, Amount{USD: 0.25}, Amount{USD: 0.5}, Amount{USD: 1}, 1, false},
		{Amount{Tokens: 1 << 40}, Amount{}, Amount{}, Amount{}, 1, true},
	} {
		assert.Equal(t, c.want, fits(c.spent, c.reserved, c.x, c.cap, c.scale), "%+v", c)
	}
	for _, name := range []string{"budget_unit", "daily_e2e_usd_budget", "daily_reference_usd_budget"} {
		assert.Error(t, operation_setting.ValidateFingerprintOption(operation_setting.FingerprintOptionKeyPrefix+name, "5"), name)
	}

	// Day 2: concurrent admissions never pass the usable cap.
	day2 := day0 + 2*86400
	require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
		_, err := model.LockFpBudgetDay(tx, day2, model.FpBudgetPoolE2E)
		return err
	}))
	runs := make([]*model.FpRun, 8)
	for i := range runs {
		runs[i] = newRun(model.FpRunKindE2E, day2+60)
	}
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for _, run := range runs {
		wg.Go(func() {
			assert.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
				adm, err := AdmitRun(tx, run, tokens(100, 100))
				if adm.Admitted {
					admitted.Add(1)
				}
				return err
			}))
		})
	}
	wg.Wait()
	assert.Equal(t, int64(7), admitted.Load(), "seven reservations of 100 fit in 750")
	assert.Equal(t, int64(700), pool(day2, model.FpBudgetPoolE2E).ReservedTokens)

	// Day 3: the guard grows a reservation in chunks of a quarter of the
	// admitted reservation (at least the shortfall) while the pool allows; a
	// confirm always.
	day3 := day0 + 3*86400
	guard := func(run *model.FpRun, side string, worst int64) bool {
		var ok bool
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			ok, err = GuardRunRequest(tx, run.Id, side, Amount{Tokens: worst})
			return err
		}))
		return ok
	}
	guarded := newRun(model.FpRunKindE2E, day3+60)
	refEst := tokens(100, 100)
	refEst.RefExpected, refEst.RefWorst = Amount{Tokens: 100}, Amount{Tokens: 100}
	adm = admit(guarded, refEst)
	// The start record keeps the admitted reservations, as StartAuditRun
	// writes them.
	require.NoError(t, model.UpdateFpRun(guarded.Id, map[string]any{"tokens_used": 90, "layer_results": testJSON(t,
		AuditRecord{Version: AuditRecordVersionV1, Budget: &AuditBudget{Reserved: adm.Reserved, RefReserved: adm.RefReserved}})}))
	assert.True(t, guard(guarded, BudgetSideAudited, 5), "90 + 5 fits the reservation of 100")
	assert.Equal(t, int64(100), stored(guarded).ReservedTokens)
	assert.True(t, guard(guarded, BudgetSideAudited, 30))
	assert.Equal(t, int64(125), stored(guarded).ReservedTokens, "a chunk of 25")
	assert.True(t, admit(newRun(model.FpRunKindE2E, day3+60), tokens(400, 600)).Admitted)
	assert.Equal(t, int64(725), pool(day3, model.FpBudgetPoolE2E).ReservedTokens)
	assert.True(t, guard(guarded, BudgetSideAudited, 40), "again a chunk of 25, a quarter of the admitted 100 (not 32 of the current 125)")
	assert.Equal(t, [2]int64{150, 750}, [2]int64{stored(guarded).ReservedTokens, pool(day3, model.FpBudgetPoolE2E).ReservedTokens})
	assert.False(t, guard(guarded, BudgetSideAudited, 61), "a chunk of 25 passes the usable 750")
	assert.Equal(t, [2]int64{150, 750}, [2]int64{stored(guarded).ReservedTokens, pool(day3, model.FpBudgetPoolE2E).ReservedTokens})
	confirmed := newRun(model.FpRunKindConfirm, day3+60)
	admit(confirmed, tokens(10, 10))
	assert.True(t, guard(confirmed, BudgetSideAudited, 500), "a confirm is always extended; without a start record by the shortfall")
	assert.Equal(t, [2]int64{500, 1250}, [2]int64{stored(confirmed).ReservedTokens, pool(day3, model.FpBudgetPoolE2E).ReservedTokens})
	assert.True(t, guard(guarded, BudgetSideReference, 150))
	assert.Equal(t, [2]int64{150, 150}, [2]int64{stored(guarded).RefReservedTokens, pool(day3, model.FpBudgetPoolReference).ReservedTokens})
	assert.False(t, guard(guarded, BudgetSideReference, 1000))
	assert.Error(t, model.DB.Transaction(func(tx *gorm.DB) error {
		_, err := GuardRunRequest(tx, guarded.Id, "filler", Amount{Tokens: 1})
		return err
	}))

	// Day 4: a run started at 23:59 UTC settles into its start's day after
	// midnight; settling is idempotent, and inside a transaction that rolls
	// back it changes nothing.
	day4 := day0 + 4*86400
	late := newRun(model.FpRunKindE2E, day4+86340)
	lateEst := tokens(100, 200)
	lateEst.RefExpected, lateEst.RefWorst = Amount{Tokens: 40}, Amount{Tokens: 40}
	assert.Equal(t, day4, admit(late, lateEst).DayStart)
	require.NoError(t, model.UpdateFpRun(late.Id, map[string]any{"tokens_used": 120, "cost_estimate": 0.5, "ref_tokens_used": 30, "ref_cost_usd": 0.25}))
	require.NoError(t, model.InsertFpRunRequests(model.DB, []model.FpRunRequest{
		{RunId: late.Id, Seq: 1, Layer: LayerKBF, SlotRole: model.FpSlotRoleAudited, Status: model.FpRunRequestStatusPlanned, SentAt: day4 + 86350},
		{RunId: late.Id, Seq: 2, Layer: LayerFC, SlotRole: model.FpSlotRoleAudited, Status: model.FpRunRequestStatusPlanned, SentAt: day4 + 86360, Estimated: true},
		{RunId: late.Id, Seq: 3, Layer: LayerLineup, SlotRole: model.FpSlotRoleAudited, Status: model.FpRunRequestStatusPlanned},
		{RunId: late.Id, ParentSeq: 3, Seq: 1, Layer: LayerLineup, SlotRole: model.FpSlotRoleReference, Status: model.FpRunRequestStatusPlanned, SentAt: day4 + 86370, Estimated: true},
	}))
	settleAt := day4 + 86400 + 60
	errRollback := errors.New("roll back")
	require.ErrorIs(t, model.DB.Transaction(func(tx *gorm.DB) error {
		settled, err := SettleRun(tx, late.Id, settleAt)
		require.NoError(t, err)
		require.True(t, settled)
		return errRollback
	}), errRollback)
	assert.Zero(t, stored(late).SettledAt, "the rolled-back settlement left nothing")
	assert.Zero(t, pool(day4, model.FpBudgetPoolE2E).SpentTokens)
	for i, want := range []bool{true, false} {
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			settled, err := SettleRun(tx, late.Id, settleAt)
			assert.Equal(t, want, settled, "settlement %d", i)
			return err
		}))
	}
	e2ePool, refPool := pool(day4, model.FpBudgetPoolE2E), pool(day4, model.FpBudgetPoolReference)
	assert.Equal(t, [5]int64{0, 120, 2, 1, 0}, [5]int64{e2ePool.ReservedTokens, e2ePool.SpentTokens, e2ePool.Requests, e2ePool.EstimatedRequests, refPool.ReservedTokens})
	assert.InDelta(t, 0.5, e2ePool.SpentUsd, 1e-9)
	assert.Equal(t, [3]int64{30, 1, 1}, [3]int64{refPool.SpentTokens, refPool.Requests, refPool.EstimatedRequests})
	assert.JSONEq(t, `{"e2e":{"tokens":120,"usd":0.5,"requests":2}}`, e2ePool.LineTotals)
	assert.JSONEq(t, `{"e2e":{"tokens":30,"usd":0.25,"requests":1}}`, refPool.LineTotals)
	nextDay, err := model.ListFpBudgetDays(day4+86400, day4+86400)
	require.NoError(t, err)
	assert.Empty(t, nextDay, "nothing is booked on the day of the settlement")
	row = stored(late)
	assert.Equal(t, [3]any{settleAt, day4, model.FpBudgetLineE2E}, [3]any{row.SettledAt, row.BudgetDay, row.BudgetLine})

	// A drift check settles into the reference pool only; a registration
	// run, never admitted, into the registration pool on its kind's line.
	require.NoError(t, model.UpdateFpRun(drift.Id, map[string]any{"ref_tokens_used": 180}))
	registration := newRun(model.FpRunKindBaseline, day0+7200)
	require.NoError(t, model.UpdateFpRun(registration.Id, map[string]any{"tokens_used": 70, "ref_tokens_used": 5, "cost_estimate": 1.5}))
	for _, run := range []*model.FpRun{drift, registration} {
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			settled, err := SettleRun(tx, run.Id, day0+86000)
			assert.True(t, settled)
			return err
		}))
	}
	assert.Equal(t, [2]int64{0, 180}, [2]int64{pool(day0, model.FpBudgetPoolReference).ReservedTokens, pool(day0, model.FpBudgetPoolReference).SpentTokens})
	assert.Equal(t, int64(1090), pool(day0, model.FpBudgetPoolE2E).ReservedTokens, "the drift settlement left the e2e pool alone")
	registrationPool := pool(day0, model.FpBudgetPoolRegistration)
	assert.Equal(t, int64(75), registrationPool.SpentTokens)
	assert.JSONEq(t, `{"baseline":{"tokens":75,"usd":1.5,"requests":0}}`, registrationPool.LineTotals)

	// Lines, days and their names.
	for kind, line := range map[string]string{model.FpRunKindE2E: model.FpBudgetLineE2E, model.FpRunKindConfirm: model.FpBudgetLineConfirm,
		model.FpRunKindChannel: model.FpBudgetLineChannelDiag, model.FpRunKindDrift: model.FpBudgetLineDrift, model.FpRunKindBaseline: ""} {
		assert.Equal(t, line, BudgetLineOf(kind), kind)
	}
	assert.Equal(t, [3]int64{day0, day0, day0 + 86400}, [3]int64{BudgetDayStart(day0), BudgetDayStart(day0 + 86399), BudgetDayStart(day0 + 86400)})
	assert.Equal(t, int64(-86400), BudgetDayStart(-1))
	assert.Equal(t, "1970-01-02", BudgetDayName(86400))
	_, err = SettleRun(model.DB, 999_999, day0)
	assert.Error(t, err, "an unknown run")

	// Estimates: measured means where the registration measured them,
	// half the output limit where it did not (LINEUP always), conditional
	// rows in the worst case only, LINEUP references and the L0 replay on
	// the reference side, child rows not at all.
	prof := BaselineTokenProfile{L1In: 10, L1Out: 4, KBFIn: 20, KBFOut: 6, FCIn: 30, FCOut: 2, L0In: 50, L0Out: 300}
	limits := OutputLimits{FC: 16, KBF: 32, Lineup: 512}
	slots := []model.FpRunRequest{{Layer: LayerL1}, {Layer: LayerKBF}, {Layer: LayerFC}, {Layer: LayerFiller}, {Layer: LayerLineup},
		{Layer: LayerLineup, Conditional: true}, {Layer: LayerL0}, {Layer: LayerLineup, ParentSeq: 1}}
	expected, worst, refExpected, refWorst := EstimateRun(slots, prof, limits, 4, Price{InPerM: 1, OutPerM: 10})
	assert.Equal(t, [4]int64{14 + 26 + 32 + 32 + 2304 + 350, 26 + 52 + 46 + 46 + 2560 + 2560 + 3*2098, 4*2304 + 366, 2*4*2560 + 2114},
		[4]int64{expected.Tokens, worst.Tokens, refExpected.Tokens, refWorst.Tokens})
	assert.InDelta(t, (50+80+50+50+4608+3050)/1e6, expected.USD, 1e-12)
	assert.InDelta(t, (170+340+190+190+2*7168+3*20530)/1e6, worst.USD, 1e-12)
	assert.InDelta(t, (4*4608+510)/1e6, refExpected.USD, 1e-12)
	assert.InDelta(t, (2*4*7168+2258)/1e6, refWorst.USD, 1e-12)
	expected, worst, _, _ = EstimateRun([]model.FpRunRequest{{Layer: LayerL1}}, BaselineTokenProfile{}, limits, 4, Price{})
	assert.Equal(t, [2]int64{128 + 8, 128 + 16}, [2]int64{expected.Tokens, worst.Tokens}, "unmeasured: a short input and half the limit")
	assert.Equal(t, Amount{Tokens: 120, USD: 1.5}, reservationOf(Amount{Tokens: 100, USD: 1}, Amount{Tokens: 120, USD: 2}, 1.5))
	assert.Equal(t, Amount{Tokens: 100}, reservationOf(Amount{Tokens: 100}, Amount{Tokens: 500}, 0.5), "the factor is at least 1")

	// The measured means: the reference's own rows with reported tokens.
	assert.Equal(t, BaselineTokenProfile{L1In: 15, L1Out: 4, KBFIn: 30, KBFOut: 6, FCIn: 15, FCOut: 3}, baselineTokenMeans([]model.FpProbeResult{
		{Layer: LayerL1, Source: sourceTarget, InputTokens: 10, OutputTokens: 4},
		{Layer: LayerL1, Source: sourceSelf, InputTokens: 20, OutputTokens: model.FpTokensMissing},
		{Layer: LayerKBF, Source: sourceSubstitute + "7", InputTokens: 1000, OutputTokens: 1000},
		{Layer: LayerKBF, Source: sourceGeneration, InputTokens: 1000, OutputTokens: 1000},
		{Layer: LayerKBF, Source: sourceFresh, InputTokens: 30, OutputTokens: 6},
		{Layer: LayerFC, Source: sourceFCDerivation, InputTokens: 10, OutputTokens: 2},
		{Layer: LayerFC, Source: sourceFCHoldout, InputTokens: 20, OutputTokens: 4},
		{Layer: LayerL0, Source: sourceTarget},
	}))
}

// auditStartFixture is a model ready for end-to-end audits once the log
// is opened: the method active, an enabled reference, its active official
// baseline listing three KBF and three FC batches, a reviewed LINEUP
// batch, the model's audit target and the audit account of its group.
type auditStartFixture struct {
	log       *logTestFixture
	version   string
	reference *model.FpReference
	baseline  *model.FpBaseline
	data      map[string]any
	target    *model.FpAuditTarget
	kbf, fc   []string
	lineup    string
}

func newAuditStartFixture(t *testing.T) *auditStartFixture {
	t.Helper()
	return newAuditStartFixtureWith(t, nil)
}

// newAuditStartFixtureWith is newAuditStartFixture under the current
// method definition as edit changes it.
func newAuditStartFixtureWith(t *testing.T, edit func(def *MethodDefinition)) *auditStartFixture {
	t.Helper()
	useTestDatabase(t)
	f := &auditStartFixture{log: useTestLog(t)}
	setFingerprintOptions(t, map[string]string{"batch_activate_after_anchor": "false", "batch_max_uses": "5",
		"e2e_base_url": "https://api.example.com"})
	deps := *configuredDeps.Load()
	deps.NotifyRoot = func(string, func(string) (string, string)) int { return 1 }
	Configure(deps)
	baselineTokensCache.Clear()
	t.Cleanup(baselineTokensCache.Clear)
	resetAuditedModelsCache()
	t.Cleanup(resetAuditedModelsCache)
	def := CurrentMethodDefinition(nil)
	if edit != nil {
		edit(&def)
	}
	method, err := ActivateMethod(def, logTestNow-1000)
	require.NoError(t, err)
	f.version = method.Version

	vector := map[string]int{}
	for i, s := range probe.L1Strings {
		vector[s.ID] = 5 + i
	}
	f.data = testBaselineData(t, "model-a")
	f.data["method_version"] = f.version
	f.data["l1"].(map[string]any)["vector"] = vector
	f.data["fc"].(map[string]any)["empty_rule"] = FCEmptyRuleInvalid
	f.reference = &model.FpReference{ModelKey: "model-a", SourceType: SourceTypeOfficial, Vendor: VendorOpenAI, Enabled: true,
		PriceInputPerM: 2, PriceOutputPerM: 8}
	require.NoError(t, model.SaveFpReference(f.reference))
	f.baseline = &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, ReferenceId: f.reference.Id, MethodVersion: f.version,
		CapturedAt: logTestNow - 500, Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, f.data)), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, f.baseline))
	store := func(row *model.FpProbeBatch, err error, reviewedAt int64) string {
		require.NoError(t, err)
		row.BaselineId, row.ReviewedAt = f.baseline.Id, reviewedAt
		require.NoError(t, model.CreateFpProbeBatch(model.DB, row))
		return row.BatchId
	}
	for range 3 {
		row, _, err := BuildBatch("model-a", f.version, kbfTestItems(t, 3))
		f.kbf = append(f.kbf, store(row, err, 0))
		row, _, err = BuildBatch("model-a", f.version, []probe.FCQuestion{
			{ID: NewProbeItemID(), Prompt: "Pick a weekday. One word only.", Categories: []string{"monday", "friday"}, Separate: 1},
			{ID: NewProbeItemID(), Prompt: "Pick a colour. One word only.", Categories: []string{"red", "blue"}, Separate: 1},
		})
		f.fc = append(f.fc, store(row, err, 0))
	}
	row, _, err := BuildBatch("model-a", f.version, lineupTestSessions(6))
	f.lineup = store(row, err, logTestNow-60)
	f.data["kbf"].(map[string]any)["batch_ids"] = f.kbf
	f.data["fc"].(map[string]any)["batch_ids"] = f.fc
	f.setData(t, f.data)

	f.target = &model.FpAuditTarget{ModelKey: "model-a", PublicName: "public-a", Enabled: true}
	require.NoError(t, model.CreateFpAuditTarget(f.target))
	group := auditDefaultGroup
	require.NoError(t, model.DB.Create(&model.FpAuditAccount{UserId: 7, TokenId: 9, AccountGroup: group, TokenGroup: group,
		ActiveGroup: fpTestActiveGroup(group), Status: model.FpAuditAccountStatusActive}).Error)
	return f
}

// setData stores data as the baseline's data.
func (f *auditStartFixture) setData(t *testing.T, data map[string]any) {
	t.Helper()
	require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, map[string]any{"data": testJSON(t, data)}))
}

// openLog creates the log, which logs the method and the baseline, and
// commits and activates the batches.
func (f *auditStartFixture) openLog(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	_, err := InitLog(ctx)
	require.NoError(t, err)
	summary, err := RunBatchLifecycle(ctx, logTestNow)
	require.NoError(t, err)
	assert.Equal(t, [2]int{7, 7}, [2]int{summary.Committed, summary.Activated})
}

// newRun inserts a pending run of the fixture's model.
func (f *auditStartFixture) newRun(t *testing.T, kind string, scheduledAt int64) *model.FpRun {
	t.Helper()
	trigger := model.FpTriggerScheduled
	if kind == model.FpRunKindConfirm {
		trigger = model.FpTriggerReject
	}
	run := &model.FpRun{Kind: kind, Path: model.FpPathE2E, ModelKey: f.target.ModelKey, AuditTargetId: f.target.Id,
		ScheduledAt: scheduledAt, TriggerKind: trigger, LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpRun(run))
	return run
}

// TestAuditDayPlanning checks the daily plan of the scheduled audits (dr
// §6.1) and the start of a run (dr §5, §6.2-§6.5) on the configured
// database: the planned counts and their separation, an idempotent plan,
// the 23:00 rule, the lab rule, the budget lowering and its notice, the
// audited models, and the start transaction: deferral behind a confirm,
// every gate in order with its notice, a refusal that leaves nothing behind,
// two concurrent starts of which one wins, the written plan, seed, batches
// and budget, the reference part dropped by the budget, and the batches a
// confirm leaves out.
func TestAuditDayPlanning(t *testing.T) {
	ctx := context.Background()
	const window = int64(3 * 3600)
	day0 := BudgetDayStart(logTestNow)
	scheduled := func(t *testing.T, from, to int64) map[string][]int64 {
		t.Helper()
		var runs []model.FpRun
		require.NoError(t, model.DB.Where("kind = ? AND trigger_kind = ? AND scheduled_at >= ? AND scheduled_at < ?",
			model.FpRunKindE2E, model.FpTriggerScheduled, from, to).Order("scheduled_at, id").Find(&runs).Error)
		out := map[string][]int64{}
		for _, run := range runs {
			assert.Equal(t, [3]any{model.FpRunStatusPending, model.FpPathE2E, model.FpLogIndexNone}, [3]any{run.Status, run.Path, run.LogIndex})
			assert.Positive(t, run.AuditTargetId)
			out[run.ModelKey] = append(out[run.ModelKey], run.ScheduledAt)
		}
		return out
	}

	t.Run("daily plan", func(t *testing.T) {
		useTestDatabase(t)
		useTestLog(t)
		setFingerprintOptions(t, map[string]string{"audit_window_minutes": "180", "audits_per_model_per_day": "2"})
		for _, target := range []*model.FpAuditTarget{
			{ModelKey: "model-a", AuditsPerDay: 3, Enabled: true},
			{ModelKey: "model-b", Enabled: true},
			{ModelKey: "model-c", Enabled: false},
		} {
			require.NoError(t, model.CreateFpAuditTarget(target))
		}
		now := logTestNow // 08:00 UTC

		// Nothing is planned without an active method, nor under one without
		// an audit suite (dr §3).
		noAudit := CurrentMethodDefinition(nil)
		noAudit.Suite.Audit = nil
		for i, def := range []*MethodDefinition{nil, &noAudit} {
			if def != nil {
				_, err := ActivateMethod(*def, now-2000)
				require.NoError(t, err)
			}
			summary, err := PlanAuditDay(day0, now)
			require.NoError(t, err)
			assert.Equal(t, PlanDaySummary{Day: day0, Reason: AuditGateMethodIncompatible}, summary, "case %d", i)
			assert.Empty(t, scheduled(t, day0, day0+86400), "case %d", i)
		}
		_, err := ActivateMethod(CurrentMethodDefinition(nil), now-1000)
		require.NoError(t, err)

		summary, err := PlanAuditDay(day0, now)
		require.NoError(t, err)
		assert.Equal(t, PlanDaySummary{Day: day0, Planned: 5}, summary)
		runs := scheduled(t, day0, day0+86400)
		assert.Equal(t, [3]int{3, 2, 0}, [3]int{len(runs["model-a"]), len(runs["model-b"]), len(runs["model-c"])},
			"a target's own count, else the setting; a disabled target gets none")
		for modelKey, starts := range runs {
			for i, start := range starts {
				assert.True(t, start >= now+300 && start <= day0+86400-window, "%s starts at %d", modelKey, start-day0)
				if i > 0 {
					assert.GreaterOrEqual(t, start-starts[i-1], window+1800, "%s: two runs are a window and 30 minutes apart", modelKey)
				}
			}
		}
		summary, err = PlanAuditDay(day0, now+60)
		require.NoError(t, err)
		assert.Equal(t, PlanDaySummary{Day: day0, AlreadyPlanned: 2}, summary, "a planned day is not planned again")

		// Tomorrow is planned from 23:00 on.
		summaries, err := PlanAuditDays(now)
		require.NoError(t, err)
		assert.Equal(t, []PlanDaySummary{{Day: day0, AlreadyPlanned: 2}}, summaries)
		summaries, err = PlanAuditDays(day0 + 23*3600)
		require.NoError(t, err)
		assert.Equal(t, []PlanDaySummary{{Day: day0}, {Day: day0 + 86400, Planned: 5}}, summaries,
			"no run of today fits after 21:00; tomorrow is planned")
		for _, starts := range scheduled(t, day0+86400, day0+2*86400) {
			for _, start := range starts {
				assert.True(t, start >= day0+86400 && start <= day0+2*86400-window)
			}
		}
		_, err = PlanAuditDay(day0+1, now)
		assert.Error(t, err, "not the start of a day")

		// Nothing is planned while audits are off, nor on a lab instance.
		setFingerprintOptions(t, map[string]string{"enabled": "false"})
		summary, err = PlanAuditDay(day0+2*86400, day0+2*86400)
		require.NoError(t, err)
		assert.Equal(t, PlanDaySummary{Day: day0 + 2*86400}, summary)
		setFingerprintOptions(t, map[string]string{"enabled": "true"})
		deps := *configuredDeps.Load()
		lab := deps
		lab.E2ELabOrigin = "http://lab.example.test"
		Configure(lab)
		summary, err = PlanAuditDay(day0+2*86400, day0+2*86400)
		require.NoError(t, err)
		assert.Equal(t, PlanDaySummary{Day: day0 + 2*86400, Lab: true}, summary)
		Configure(deps)
		assert.Empty(t, scheduled(t, day0+2*86400, day0+3*86400))
	})

	t.Run("lowering", func(t *testing.T) {
		plan := func(n []int, lastRun []int64, expected Amount) []*planTarget {
			out := make([]*planTarget, len(n))
			for i := range n {
				out[i] = &planTarget{target: model.FpAuditTarget{Id: int64(i + 1)}, n: n[i], lastRun: lastRun[i], expected: expected}
			}
			return out
		}
		counts := func(plan []*planTarget) []int {
			out := make([]int, len(plan))
			for i, pt := range plan {
				out[i] = pt.n
			}
			return out
		}
		for name, c := range map[string]struct {
			n        []int
			lastRun  []int64
			expected Amount
			fixed    Amount
			cap      Amount
			want     []int
		}{
			"fits":                        {[]int{3, 2, 1}, []int64{0, 0, 0}, Amount{Tokens: 100}, Amount{}, Amount{Tokens: 600}, []int{3, 2, 1}},
			"largest counts first":        {[]int{3, 2, 1}, []int64{0, 0, 0}, Amount{Tokens: 100}, Amount{}, Amount{Tokens: 450}, []int{1, 2, 1}},
			"least recently audited kept": {[]int{3, 2, 1}, []int64{500, 100, 300}, Amount{Tokens: 100}, Amount{}, Amount{Tokens: 250}, []int{0, 1, 1}},
			"ties by target id":           {[]int{1, 1, 1}, []int64{100, 100, 100}, Amount{Tokens: 100}, Amount{}, Amount{Tokens: 200}, []int{1, 1, 0}},
			"nothing fits":                {[]int{2, 2, 2}, []int64{0, 0, 0}, Amount{Tokens: 100}, Amount{}, Amount{Tokens: 50}, []int{0, 0, 0}},
			"a USD cap counts when set":   {[]int{2, 1, 1}, []int64{0, 0, 0}, Amount{USD: 0.4}, Amount{}, Amount{USD: 1.3}, []int{1, 1, 1}},
			"no cap":                      {[]int{9, 9, 9}, []int64{0, 0, 0}, Amount{Tokens: 1 << 30}, Amount{}, Amount{}, []int{9, 9, 9}},
			"runs planned earlier count":  {[]int{2, 1, 1}, []int64{0, 0, 0}, Amount{Tokens: 100}, Amount{Tokens: 200}, Amount{Tokens: 400}, []int{1, 1, 0}},
			"earlier runs fill the cap":   {[]int{1, 1, 1}, []int64{0, 0, 0}, Amount{Tokens: 100}, Amount{Tokens: 400}, Amount{Tokens: 400}, []int{0, 0, 0}},
		} {
			p := plan(c.n, c.lastRun, c.expected)
			lowerAuditFrequency(p, c.fixed, c.cap, 1)
			assert.Equal(t, c.want, counts(p), name)
		}
	})

	t.Run("lowering holds for the day", func(t *testing.T) {
		useTestDatabase(t)
		useTestLog(t)
		baselineTokensCache.Clear()
		t.Cleanup(baselineTokensCache.Clear)
		deps := *configuredDeps.Load()
		deps.NotifyRoot = func(string, func(string) (string, string)) int { return 1 }
		Configure(deps)
		_, err := ActivateMethod(CurrentMethodDefinition(nil), logTestNow-1000)
		require.NoError(t, err)
		for _, key := range []string{"model-a", "model-b", "model-c"} {
			require.NoError(t, model.CreateFpBaseline(model.DB, &model.FpBaseline{ModelKey: key, SourceType: SourceTypeOfficial,
				CapturedAt: logTestNow - 500, Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, testBaselineData(t, key))),
				LogIndex: model.FpLogIndexNone}))
			require.NoError(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: key, Enabled: true}))
		}
		def, err := activeAuditMethod(model.DB)
		require.NoError(t, err)
		one, err := auditExpectedCost(def, "model-a")
		require.NoError(t, err)
		require.Positive(t, one.Tokens)
		setFingerprintOptions(t, map[string]string{"audits_per_model_per_day": "1", "confirm_reserve_share": "0",
			"daily_e2e_token_budget": strconv.FormatInt(2*one.Tokens+1, 10)})

		lowered := PlanDaySummary{Day: day0, Lowered: true, Removed: 1, Dropped: []string{"model-c"}}
		summary, err := PlanAuditDay(day0, logTestNow)
		require.NoError(t, err)
		want := lowered
		want.Planned = 2
		assert.Equal(t, want, summary, "two audits fit the cap; the targets least recently audited are kept, ties by id")
		summary, err = PlanAuditDay(day0, logTestNow+60)
		require.NoError(t, err)
		want = lowered
		want.AlreadyPlanned = 2
		assert.Equal(t, want, summary, "the runs planned earlier count, so the dropped model stays dropped at the next tick")
		runs := scheduled(t, day0, day0+86400)
		assert.Equal(t, [3]int{1, 1, 0}, [3]int{len(runs["model-a"]), len(runs["model-b"]), len(runs["model-c"])})
		var notices []model.FpAdminNotice
		require.NoError(t, model.DB.Where("kind = ?", NoticeBudgetFrequencyLowered).Find(&notices).Error)
		assert.Len(t, notices, 1, "one notice for the day")

		// A run cancelled before it sent anything gives its share back.
		var run model.FpRun
		require.NoError(t, model.DB.Where("model_key = ?", "model-b").First(&run).Error)
		cancelled, err := model.CancelFpRun(run.Id, AuditGateBudget)
		require.NoError(t, err)
		require.True(t, cancelled)
		summary, err = PlanAuditDay(day0, logTestNow+120)
		require.NoError(t, err)
		assert.Equal(t, PlanDaySummary{Day: day0, Planned: 1, AlreadyPlanned: 2}, summary)
		var count int64
		require.NoError(t, model.DB.Model(&model.FpRun{}).Where("model_key = ? AND status = ?", "model-c", model.FpRunStatusPending).Count(&count).Error)
		assert.Equal(t, int64(1), count)
	})

	t.Run("start", func(t *testing.T) {
		f := newAuditStartFixture(t)
		now := logTestNow
		getRun := func(id int64) *model.FpRun {
			run, err := model.GetFpRun(id)
			require.NoError(t, err)
			return run
		}
		start := func(run *model.FpRun, at int64) StartOutcome {
			t.Helper()
			out, err := StartAuditRun(ctx, run.Id, at)
			require.NoError(t, err)
			return out
		}
		uses := func() map[string]int {
			var batches []model.FpProbeBatch
			require.NoError(t, model.DB.Find(&batches).Error)
			out := map[string]int{}
			for _, b := range batches {
				out[b.BatchId] = b.Uses
			}
			return out
		}
		noticeParams := func(kind, subject string) string {
			t.Helper()
			var rows []model.FpAdminNotice
			require.NoError(t, model.DB.Where("kind = ? AND subject = ?", kind, subject).Find(&rows).Error)
			require.Len(t, rows, 1, "%s about %s", kind, subject)
			return rows[0].LastDetail
		}
		refused := func(run *model.FpRun, out StartOutcome, reason string) {
			t.Helper()
			assert.Equal(t, StartOutcome{Cancelled: true, Reason: reason}, out)
			stored := getRun(run.Id)
			assert.Equal(t, [3]any{model.FpRunStatusCancelled, reason, ""}, [3]any{stored.Status, stored.DecisionReason, stored.Seed})
			requests, err := model.ListFpRunRequests(run.Id)
			require.NoError(t, err)
			assert.Empty(t, requests, "a refused run plans nothing")
		}

		// Gate 0 refuses before genesis: the log cannot back the audit.
		early := f.newRun(t, model.FpRunKindE2E, now)
		refused(early, start(early, now), AuditGateLogNotReady)
		f.openLog(t)

		// What makes a baseline compatible with the audit method (dr §5.3).
		def, err := activeAuditMethod(model.DB)
		require.NoError(t, err)
		var data BaselineData
		require.NoError(t, common.UnmarshalJsonStr(testJSON(t, f.data), &data))
		require.NoError(t, AuditCompatible(def, data))
		noAudit := def
		noAudit.Suite.Audit = nil
		for name, c := range map[string]struct {
			def    MethodDefinition
			mutate func(b *BaselineData)
		}{
			"no audit suite":      {noAudit, func(*BaselineData) {}},
			"no FC fingerprint":   {def, func(b *BaselineData) { b.FC = nil }},
			"two items a request": {def, func(b *BaselineData) { b.KBF.ItemsPerRequest = 2 }},
			"legacy empty rule":   {def, func(b *BaselineData) { b.FC.EmptyRule = "" }},
			"unknown method":      {def, func(b *BaselineData) { b.MethodVersion = "v9" }},
		} {
			var b BaselineData
			require.NoError(t, common.UnmarshalJsonStr(testJSON(t, f.data), &b))
			c.mutate(&b)
			assert.ErrorIs(t, AuditCompatible(c.def, b), ErrAuditIncompatible, name)
		}

		// A run whose schedule passed a window ago is not started.
		missed := f.newRun(t, model.FpRunKindE2E, now-window-1)
		refused(missed, start(missed, now), AuditGateMissedSchedule)

		// Each gate refuses in its turn, rolled back: no batch use is
		// counted and no budget is reserved; some notify root.
		setData := func(mutate func(data map[string]any)) func() {
			return func() {
				var changed map[string]any
				require.NoError(t, common.UnmarshalJsonStr(testJSON(t, f.data), &changed))
				mutate(changed)
				f.setData(t, changed)
			}
		}
		updateTarget := func(column string, value any) func() {
			return func() {
				require.NoError(t, model.DB.Model(&model.FpAuditTarget{}).Where("id = ?", f.target.Id).Update(column, value).Error)
			}
		}
		setBaselineStatus := func(status string) func() {
			return func() { require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, map[string]any{"status": status})) }
		}
		deps := *configuredDeps.Load()
		kbfUses := func(n int) func() {
			return func() {
				require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("batch_id IN ?", f.kbf[1:]).Update("uses", n).Error)
			}
		}
		for _, c := range []struct {
			reason         string
			setup, restore func()
			notice         [3]string // kind, subject, params
		}{
			{AuditGateDisabled, func() { setFingerprintOptions(t, map[string]string{"enabled": "false"}) },
				func() { setFingerprintOptions(t, map[string]string{"enabled": "true"}) }, [3]string{}},
			{AuditGateLabInstance, func() {
				lab := deps
				lab.E2ELabOrigin = "http://lab.example.test"
				Configure(lab)
			}, func() { Configure(deps) }, [3]string{}},
			{AuditGateE2ENotConfigured, func() { setFingerprintOptions(t, map[string]string{"e2e_base_url": ""}) },
				func() { setFingerprintOptions(t, map[string]string{"e2e_base_url": "https://api.example.com"}) }, [3]string{}},
			{AuditGateBaselineStale, setBaselineStatus(model.FpBaselineStatusStale), setBaselineStatus(model.FpBaselineStatusActive), [3]string{}},
			{AuditGateMethodIncompatible, setData(func(data map[string]any) { delete(data["fc"].(map[string]any), "empty_rule") }), setData(func(map[string]any) {}),
				[3]string{NoticeMethodIncompatible, "model:model-a", fmt.Sprintf(`{"Model":"model-a","Version":%q,"Baseline":%d}`, f.version, f.baseline.Id)}},
			{AuditGateTargetDisabled, updateTarget("enabled", false), updateTarget("enabled", true), [3]string{}},
			{AuditGateBankLow, kbfUses(5), kbfUses(0),
				[3]string{NoticeBankLow, "bank:kbf:model-a", `{"Model":"model-a","Layer":"kbf","Eligible":1,"Days":2}`}},
			{AuditGateAccountMissing, updateTarget("audit_group", "vip"), updateTarget("audit_group", ""),
				[3]string{NoticeAccountMissing, "group:vip", `{"Group":"vip","Model":"model-a"}`}},
			{AuditGateBudget, func() { setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "1"}) },
				func() { setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "3000000"}) }, [3]string{}},
		} {
			run := f.newRun(t, model.FpRunKindE2E, now)
			before := uses()
			c.setup()
			out := start(run, now)
			c.restore()
			refused(run, out, c.reason)
			assert.Equal(t, before, uses(), "%s: no batch use is counted", c.reason)
			if c.notice[0] != "" {
				assert.JSONEq(t, c.notice[2], noticeParams(c.notice[0], c.notice[1]), c.reason)
			}
		}
		days, err := model.ListFpBudgetDays(day0, day0)
		require.NoError(t, err)
		for _, d := range days {
			assert.Zero(t, d.ReservedTokens, "no refused run reserved budget")
		}
		unknown := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: "model-y", ScheduledAt: now,
			TriggerKind: model.FpTriggerScheduled, LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpRun(unknown))
		refused(unknown, start(unknown, now), AuditGateNoBaseline)

		// An e2e run waits behind a pending confirm of its model, unless that
		// pushes it past its day.
		confirm := f.newRun(t, model.FpRunKindConfirm, now)
		waiting := f.newRun(t, model.FpRunKindE2E, now)
		assert.Equal(t, StartOutcome{Deferred: true}, start(waiting, now))
		moved := getRun(waiting.Id)
		assert.Equal(t, model.FpRunStatusPending, moved.Status)
		assert.True(t, moved.ScheduledAt >= now+3600+600 && moved.ScheduledAt < now+3600+3600,
			"after the confirm's window, 10 to 60 minutes later: %d", moved.ScheduledAt-now)
		lateAt := day0 + 86400 - window - 600
		late := f.newRun(t, model.FpRunKindE2E, lateAt)
		refused(late, start(late, lateAt), AuditGateDeferredPastDay)
		cancelled, err := model.CancelFpRun(confirm.Id, AuditStopCancelled)
		require.NoError(t, err)
		require.True(t, cancelled)

		// Two nodes start the same run: one claims it, the other loses.
		run := f.newRun(t, model.FpRunKindE2E, now)
		before := uses()
		outs := make([]StartOutcome, 2)
		var wg sync.WaitGroup
		for i := range outs {
			wg.Go(func() {
				out, err := StartAuditRun(ctx, run.Id, now)
				assert.NoError(t, err)
				outs[i] = out
			})
		}
		wg.Wait()
		won := slices.IndexFunc(outs, func(o StartOutcome) bool { return o.Started })
		require.GreaterOrEqual(t, won, 0, "%+v", outs)
		assert.Equal(t, StartOutcome{Lost: true}, outs[1-won])
		out := outs[won]
		assert.True(t, out.Admission.Admitted && out.Admission.RefAdmitted)
		assert.Empty(t, out.Skipped)
		assert.Equal(t, StartOutcome{Lost: true}, start(run, now), "a started run is not started again")

		stored := getRun(run.Id)
		assert.Equal(t, model.FpRunStatusRunning, stored.Status)
		assert.Equal(t, [3]int64{now, now + window, day0}, [3]int64{stored.StartedAt, stored.WindowEnd, stored.BudgetDay})
		assert.Equal(t, [4]any{f.baseline.Id, f.version, 7, model.FpBudgetLineE2E}, [4]any{stored.BaselineId, stored.MethodVersion, stored.UserId, stored.BudgetLine})
		assert.Equal(t, [2]string{"api.example.com", model.FpNetworkPolicyPublic}, [2]string{stored.TargetHost, stored.NetworkPolicy})
		var batchIDs []string
		require.NoError(t, common.UnmarshalJsonStr(string(stored.BatchIds), &batchIDs))
		require.Len(t, batchIDs, 3, "the KBF, FC and LINEUP batches, in layer order")
		assert.Contains(t, f.kbf, batchIDs[0])
		assert.Contains(t, f.fc, batchIDs[1])
		assert.Equal(t, f.lineup, batchIDs[2])
		after := uses()
		for id, n := range after {
			want := before[id]
			if slices.Contains(batchIDs, id) {
				want++
			}
			assert.Equal(t, want, n, "batch %s: one use per started run", id)
		}
		var roots []string
		for _, id := range batchIDs {
			b, err := model.GetFpProbeBatchByBatchID(id)
			require.NoError(t, err)
			roots = append(roots, b.MerkleRoot)
		}
		assert.Equal(t, FormatAuditSeed(AuditSeed(run.Id, roots, now)), stored.Seed)
		requests, err := model.ListFpRunRequests(run.Id)
		require.NoError(t, err)
		layers, conditional := map[string]int{}, 0
		for _, r := range requests {
			layers[r.Layer]++
			if r.Conditional {
				conditional++
			}
			assert.Equal(t, model.FpRunRequestStatusPlanned, r.Status)
			assert.True(t, r.DueAt >= now && r.DueAt < now+window)
		}
		assert.Equal(t, map[string]int{LayerL1: 18, LayerKBF: 6, LayerFC: 20, LayerLineup: 5, LayerL0: 1}, layers)
		assert.Equal(t, 1, conditional, "the spare LINEUP turn")
		planHash, err := AuditPlanHash(requests, now)
		require.NoError(t, err)
		assert.Equal(t, planHash, stored.PlanHash)
		assert.JSONEq(t, `{"planned":50}`, stored.Progress)
		var record AuditRecord
		require.NoError(t, common.UnmarshalJsonStr(string(stored.LayerResults), &record))
		assert.Equal(t, [5]any{AuditRecordVersionV1, stored.Seed, stored.PlanHash, now, now + window},
			[5]any{record.Version, record.Seed, record.PlanHash, record.WindowStart, record.WindowEnd})
		assert.Equal(t, 50, record.Requests.Planned)
		assert.Equal(t, []string{"fillers: " + FillersNoneConfigured}, record.Notes)
		assert.Positive(t, stored.ReservedTokens)
		assert.Positive(t, stored.RefReservedTokens, "LINEUP references and the L0 replay")
		assert.Equal(t, &AuditBudget{Reserved: Amount{Tokens: stored.ReservedTokens, USD: stored.ReservedUsd},
			RefReserved: Amount{Tokens: stored.RefReservedTokens, USD: stored.RefReservedUsd}}, record.Budget, "the admitted reservations")
		days, err = model.ListFpBudgetDays(day0, day0)
		require.NoError(t, err)
		reserved := map[string]int64{}
		for _, d := range days {
			reserved[d.Pool] = d.ReservedTokens
		}
		assert.Equal(t, map[string]int64{model.FpBudgetPoolE2E: stored.ReservedTokens, model.FpBudgetPoolReference: stored.RefReservedTokens}, reserved)

		// Without room in the reference pool the audit starts without its
		// LINEUP and L0 slots: the LINEUP batch is not drawn (no use, not in
		// batch_ids or the seed), and the e2e reservation covers the rest.
		setFingerprintOptions(t, map[string]string{"daily_reference_token_budget": "1"})
		noRef := f.newRun(t, model.FpRunKindE2E, now)
		before = uses()
		out = start(noRef, now)
		setFingerprintOptions(t, map[string]string{"daily_reference_token_budget": "500000"})
		assert.True(t, out.Started)
		assert.Equal(t, map[string]string{LayerLineup: AuditSkipBudget, LayerL0: AuditSkipBudget}, out.Skipped)
		requests, err = model.ListFpRunRequests(noRef.Id)
		require.NoError(t, err)
		layers = map[string]int{}
		for i, r := range requests {
			layers[r.Layer]++
			assert.Equal(t, i+1, r.Seq, "the remaining rows are numbered again")
		}
		assert.Equal(t, map[string]int{LayerL1: 18, LayerKBF: 6, LayerFC: 20}, layers)
		stored = getRun(noRef.Id)
		assert.Zero(t, stored.RefReservedTokens)
		require.NoError(t, common.UnmarshalJsonStr(string(stored.BatchIds), &batchIDs))
		require.Len(t, batchIDs, 2, "the KBF and FC batches only")
		assert.Equal(t, before[f.lineup], uses()[f.lineup], "the LINEUP batch's use is not counted")
		roots = nil
		for _, id := range batchIDs {
			b, err := model.GetFpProbeBatchByBatchID(id)
			require.NoError(t, err)
			roots = append(roots, b.MerkleRoot)
		}
		assert.Equal(t, FormatAuditSeed(AuditSeed(noRef.Id, roots, now)), stored.Seed)
		prof, err := BaselineTokens(f.baseline.Id)
		require.NoError(t, err)
		expectedCost, worstCost, _, _ := EstimateRun(requests, prof, data.Profile.Limits, def.Suite.Lineup.References,
			Price{InPerM: 2, OutPerM: 8, Basis: PriceBasisReferenceList})
		assert.Equal(t, reservationOf(expectedCost, worstCost, operation_setting.GetFingerprintSetting().BudgetReserveFactor).Tokens, stored.ReservedTokens,
			"reserved for the slots it sends")
		require.NoError(t, common.UnmarshalJsonStr(string(stored.LayerResults), &record))
		assert.Equal(t, out.Skipped, record.Skipped)
		planHash, err = AuditPlanHash(requests, now)
		require.NoError(t, err)
		assert.Equal(t, planHash, stored.PlanHash)

		// A disabled reference cannot answer: LINEUP is skipped and its batch
		// left alone; L0 is still planned.
		require.NoError(t, model.DB.Model(&model.FpReference{}).Where("id = ?", f.reference.Id).Update("enabled", false).Error)
		refOff := f.newRun(t, model.FpRunKindE2E, now)
		before = uses()
		out = start(refOff, now)
		require.NoError(t, model.DB.Model(&model.FpReference{}).Where("id = ?", f.reference.Id).Update("enabled", true).Error)
		assert.True(t, out.Started)
		assert.Equal(t, map[string]string{LayerLineup: AuditSkipReferenceUnavailable}, out.Skipped)
		assert.Equal(t, before[f.lineup], uses()[f.lineup])
		requests, err = model.ListFpRunRequests(refOff.Id)
		require.NoError(t, err)
		layers = map[string]int{}
		for _, r := range requests {
			layers[r.Layer]++
		}
		assert.Equal(t, map[string]int{LayerL1: 18, LayerKBF: 6, LayerFC: 20, LayerL0: 1}, layers)

		// A confirm leaves out the batches of the model's last decided run:
		// it draws other KBF and FC batches and goes without LINEUP; with
		// every batch left out it is refused and root is told.
		decided := func(finishedAt int64, ids []string) {
			require.NoError(t, model.CreateFpRun(&model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: "model-a",
				Status: model.FpRunStatusSucceeded, Result: judge.ResultReject, FinishedAt: finishedAt, NetworkPolicy: model.FpNetworkPolicyPublic,
				BatchIds: model.LongText(testJSON(t, ids)), LogIndex: model.FpLogIndexNone}))
		}
		decided(now-200, []string{f.kbf[0], f.fc[0], f.lineup})
		confirm = f.newRun(t, model.FpRunKindConfirm, now)
		out = start(confirm, now)
		assert.True(t, out.Started)
		assert.Equal(t, map[string]string{LayerLineup: AuditSkipNoLineupPool}, out.Skipped)
		stored = getRun(confirm.Id)
		require.NoError(t, common.UnmarshalJsonStr(string(stored.BatchIds), &batchIDs))
		require.Len(t, batchIDs, 2)
		assert.Contains(t, f.kbf[1:], batchIDs[0])
		assert.Contains(t, f.fc[1:], batchIDs[1])
		assert.Equal(t, model.FpBudgetLineConfirm, stored.BudgetLine)
		assert.Equal(t, now+3600, stored.WindowEnd, "a confirm's window is confirm_window_minutes")

		decided(now-100, append(append(slices.Clone(f.kbf), f.fc...), f.lineup))
		exhausted := f.newRun(t, model.FpRunKindConfirm, now)
		before = uses()
		refused(exhausted, start(exhausted, now), AuditGateNoFreshBatches)
		assert.Equal(t, before, uses())
		assert.JSONEq(t, fmt.Sprintf(`{"Model":"model-a","Run":%d,"Attempts":0}`, exhausted.Id),
			noticeParams(NoticeConfirmUnresolved, "model:model-a"))

		// Planning tomorrow when one audit of the model costs more than the
		// cap allows: its audits are dropped and root is told.
		setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "1"})
		day1 := day0 + 86400
		summary, err := PlanAuditDay(day1, day1-3600)
		require.NoError(t, err)
		assert.Equal(t, PlanDaySummary{Day: day1, Lowered: true, Removed: 2, Dropped: []string{"model-a"}}, summary)
		assert.Empty(t, scheduled(t, day1, day1+86400))
		assert.JSONEq(t, `{"Pool":"e2e","Day":"`+BudgetDayName(day1)+`","Skipped":2}`,
			noticeParams(NoticeBudgetFrequencyLowered, "budget:e2e:"+BudgetDayName(day1)))
		setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "3000000"})

		// A lab evaluation run (dr §26.2) starts with its stored options: the
		// scenario group's account, its own window, the lab origin, and
		// batch uses left unchanged.
		evalDef := CurrentMethodDefinition(nil)
		evalAudit := *evalDef.Suite.Audit
		evalAudit.Evaluation = map[string]string{"honest": "result:REJECT"}
		evalDef.Suite.Audit = &evalAudit
		_, err = ActivateMethod(evalDef, now)
		require.NoError(t, err)
		scenarioGroup := "eval_honest"
		require.NoError(t, model.DB.Create(&model.FpAuditAccount{UserId: 11, TokenId: 12, AccountGroup: scenarioGroup, TokenGroup: scenarioGroup,
			ActiveGroup: fpTestActiveGroup(scenarioGroup), Status: model.FpAuditAccountStatusActive}).Error)
		options := `{"scenario":"honest","audit_group":"eval_honest","window_seconds":1200,"count_batch_use":false}`
		evalRun := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, ModelKey: f.target.ModelKey, AuditTargetId: f.target.Id,
			ScheduledAt: now, TriggerKind: model.FpTriggerEval, TriggerRef: "eval:honest", Progress: `{"eval":` + options + `}`,
			LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpRun(evalRun))
		cancelled, err = model.CancelFpRun(confirm.Id, AuditStopCancelled)
		require.NoError(t, err)
		require.True(t, cancelled, "a lab instance runs no confirm")
		lab := deps
		lab.E2ELabOrigin = "http://lab.example.test:3000"
		Configure(lab)
		before = uses()
		out = start(evalRun, now)
		Configure(deps)
		require.True(t, out.Started, "%+v", out)
		assert.Equal(t, before, uses(), "an evaluation run that does not count uses leaves them unchanged")
		stored = getRun(evalRun.Id)
		assert.Equal(t, [4]any{11, now + 1200, "lab.example.test", model.FpNetworkPolicyLab},
			[4]any{stored.UserId, stored.WindowEnd, stored.TargetHost, stored.NetworkPolicy})
		require.NoError(t, common.UnmarshalJsonStr(string(stored.BatchIds), &batchIDs))
		assert.Len(t, batchIDs, 3, "KBF, FC and LINEUP batches, all drawn without a use")
		requests, err = model.ListFpRunRequests(evalRun.Id)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(`{"planned":%d,"eval":{"scenario":"honest","audit_group":"eval_honest","window_seconds":1200,"count_batch_use":false}}`,
			len(requests)), stored.Progress, "the options stay with the run")
		for _, r := range requests {
			assert.True(t, r.DueAt >= now && r.DueAt < now+1200)
		}
	})
}

// TestAuditedModelsAndRetention checks which models the end-to-end audits
// cover (dr §5.1, §21 item 10): every enabled target with the baseline
// SelectAuditBaseline picks, the reason a model is not audited now
// (no_baseline, method_incompatible, bank_low, account_missing) and whether
// its baseline is stale (stale status, or older than the freshness limit),
// cached for a minute.
func TestAuditedModelsAndRetention(t *testing.T) {
	f := newAuditStartFixture(t)
	f.openLog(t)
	now := logTestNow
	audited := func(at int64) []AuditedModel {
		t.Helper()
		resetAuditedModelsCache()
		models, err := AuditedModels(at)
		require.NoError(t, err)
		return models
	}
	ready := AuditedModel{TargetID: f.target.Id, PublicName: "public-a", ModelKey: "model-a", AuditGroup: auditDefaultGroup,
		ReferenceID: f.reference.Id, SourceType: SourceTypeOfficial, BaselineID: f.baseline.Id}

	other := &model.FpAuditTarget{ModelKey: "model-z", Enabled: true}
	require.NoError(t, model.CreateFpAuditTarget(other))
	models := audited(now)
	assert.Equal(t, []AuditedModel{ready,
		{TargetID: other.Id, PublicName: "model-z", ModelKey: "model-z", AuditGroup: auditDefaultGroup, Skip: AuditGateNoBaseline}}, models)
	require.NoError(t, model.DB.Model(&model.FpAuditTarget{}).Where("id = ?", other.Id).Update("enabled", false).Error)
	cached, err := AuditedModels(now + 59)
	require.NoError(t, err)
	assert.Equal(t, models, cached, "cached for a minute")
	fresh, err := AuditedModels(now + 60)
	require.NoError(t, err)
	assert.Equal(t, []AuditedModel{ready}, fresh, "a disabled target is not audited")
	baseline, _, err := SelectAuditBaseline("model-a")
	require.NoError(t, err)
	assert.Equal(t, f.baseline.Id, baseline.Id)

	def, err := activeAuditMethod(model.DB)
	require.NoError(t, err)
	maxAge := int64(def.Thresholds.BaselineMaxAgeDays) * 86400
	updateBaseline := func(column string, value any) func() {
		return func() { require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, map[string]any{column: value})) }
	}
	legacyData := func() {
		var changed map[string]any
		require.NoError(t, common.UnmarshalJsonStr(testJSON(t, f.data), &changed))
		delete(changed["fc"].(map[string]any), "empty_rule")
		f.setData(t, changed)
	}
	kbfUses := func(n int) func() {
		return func() {
			require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("batch_id IN ?", f.kbf[1:]).Update("uses", n).Error)
		}
	}
	auditGroup := func(group string) func() {
		return func() {
			require.NoError(t, model.DB.Model(&model.FpAuditTarget{}).Where("id = ?", f.target.Id).Update("audit_group", group).Error)
		}
	}
	for _, c := range []struct {
		name           string
		setup, restore func()
		group, skip    string
		stale          bool
	}{
		{"baseline measured under the legacy empty rule", legacyData, func() { f.setData(t, f.data) }, auditDefaultGroup, AuditGateMethodIncompatible, false},
		{"one eligible KBF batch", kbfUses(5), kbfUses(0), auditDefaultGroup, AuditGateBankLow, false},
		{"no active account in the group", auditGroup("vip"), auditGroup(""), "vip", AuditGateAccountMissing, false},
		{"stale status", updateBaseline("status", model.FpBaselineStatusStale), updateBaseline("status", model.FpBaselineStatusActive), auditDefaultGroup, "", true},
		{"captured past the freshness limit", updateBaseline("captured_at", now-maxAge-1), updateBaseline("captured_at", logTestNow-500), auditDefaultGroup, "", true},
	} {
		c.setup()
		got := audited(now)
		c.restore()
		want := ready
		want.AuditGroup, want.Skip, want.BaselineStale = c.group, c.skip, c.stale
		assert.Equal(t, []AuditedModel{want}, got, c.name)
	}
	assert.Equal(t, []AuditedModel{ready}, audited(now), "every condition was restored")

	// Under a method without an audit suite no model is audited, and a stale
	// baseline still reads stale.
	noAudit := CurrentMethodDefinition(nil)
	noAudit.Suite.Audit = nil
	_, err = ActivateMethod(noAudit, now)
	require.NoError(t, err)
	updateBaseline("status", model.FpBaselineStatusStale)()
	want := ready
	want.Skip, want.BaselineStale = AuditGateMethodIncompatible, true
	assert.Equal(t, []AuditedModel{want}, audited(now))

	// The public name: an empty one is filled with the model key on create
	// and on update, and a name is unique.
	named := &model.FpAuditTarget{ModelKey: "model-y"}
	require.NoError(t, model.CreateFpAuditTarget(named))
	assert.Equal(t, "model-y", named.PublicName)
	require.NoError(t, model.UpdateFpAuditTarget(named.Id, map[string]any{"public_name": "public-y"}))
	require.NoError(t, model.UpdateFpAuditTarget(named.Id, map[string]any{"public_name": ""}))
	stored, err := model.GetFpAuditTarget(named.Id)
	require.NoError(t, err)
	assert.Equal(t, "model-y", stored.PublicName)
	assert.Error(t, model.CreateFpAuditTarget(&model.FpAuditTarget{ModelKey: "model-x", PublicName: "public-a"}), "a duplicate public name")
	assert.Error(t, model.UpdateFpAuditTarget(named.Id, map[string]any{"public_name": "public-a"}), "a duplicate public name")
	byName, err := model.GetFpAuditTargetByPublicName("public-a")
	require.NoError(t, err)
	assert.Equal(t, f.target.Id, byName.Id)

	t.Run("maintenance retention and notices", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		ctx := context.Background()
		const day = int64(86400)
		now := logTestNow + 11*day
		f.log.now.Store(now)
		s := operation_setting.GetFingerprintSetting()
		resultCut, requestCut := now-int64(s.ProbeResultRetentionDays)*day, now-int64(s.RunRequestRetentionDays)*day

		// Finished runs with two probe results and two request rows each:
		// logged (as entry 1, a non-zero index GORM does not replace by the
		// column default), settled and monitored, so retention is the only
		// step that touches them.
		insert := func(kind string, finishedAt, logIndex int64, probes int) int64 {
			t.Helper()
			run := &model.FpRun{Kind: kind, Path: model.FpPathE2E, ModelKey: "model-a", Status: model.FpRunStatusSucceeded,
				Result: judge.ResultPass, NetworkPolicy: model.FpNetworkPolicyPublic, StartedAt: finishedAt - 600, FinishedAt: finishedAt,
				SettledAt: finishedAt, MonitoredAt: finishedAt, LogIndex: logIndex, ProbesSent: probes}
			require.NoError(t, model.CreateFpRun(run))
			require.NoError(t, model.InsertFpProbeResults(model.DB, []model.FpProbeResult{
				{RunId: run.Id, Layer: LayerKBF, Source: sourceAudited, ProbeId: "p1"},
				{RunId: run.Id, Layer: LayerKBF, Source: sourceAudited, ProbeId: "p2"}}))
			require.NoError(t, model.DB.Create(&[]model.FpRunRequest{{RunId: run.Id, Seq: 1, Layer: LayerKBF},
				{RunId: run.Id, Seq: 2, Layer: LayerKBF}}).Error)
			return run.Id
		}
		rows := func(runID int64) [2]int64 {
			t.Helper()
			var results, requests int64
			require.NoError(t, model.DB.Model(&model.FpProbeResult{}).Where("run_id = ?", runID).Count(&results).Error)
			require.NoError(t, model.DB.Model(&model.FpRunRequest{}).Where("run_id = ?", runID).Count(&requests).Error)
			return [2]int64{results, requests}
		}
		oldAudit := insert(model.FpRunKindE2E, resultCut-60, 1, 2)
		oldRegistration := insert(model.FpRunKindBaseline, resultCut-60, model.FpLogIndexNone, 0)
		monthOld := insert(model.FpRunKindConfirm, requestCut-60, 1, 2)
		recent := insert(model.FpRunKindE2E, requestCut+3600, 1, 2)

		// Ledger rows: one past the 400 days, one inside, and today's e2e
		// pool 10 tokens past its cap.
		today := BudgetDayStart(now)
		caps := CurrentBudgetCaps(s)
		require.Positive(t, caps.E2E.Tokens)
		for _, row := range []model.FpBudgetDay{
			{DayStart: today - 401*day, Pool: model.FpBudgetPoolE2E},
			{DayStart: today - 399*day, Pool: model.FpBudgetPoolE2E},
			{DayStart: today, Pool: model.FpBudgetPoolE2E, SpentTokens: caps.E2E.Tokens - 5, ReservedTokens: 15},
		} {
			require.NoError(t, model.DB.Create(&row).Error)
		}
		// A LINEUP draft waits for its spot check, and two of the three KBF
		// batches are used up.
		lineup, _, err := BuildBatch("model-a", f.version, lineupTestSessions(6))
		require.NoError(t, err)
		require.NoError(t, model.CreateFpProbeBatch(model.DB, lineup))
		require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("batch_id IN ?", f.kbf[1:]).Update("uses", 5).Error)

		summary, err := RunMaintenance(ctx, now)
		require.NoError(t, err)
		assert.Equal(t, [4]int64{2, 6, 1, 0}, [4]int64{summary.ProbeResultsDeleted, summary.RunRequestsDeleted, summary.BudgetDaysDeleted,
			int64(summary.Errors)})
		assert.Equal(t, [4][2]int64{{0, 0}, {2, 0}, {2, 0}, {2, 2}}, [4][2]int64{rows(oldAudit), rows(oldRegistration), rows(monthOld), rows(recent)},
			"audit results past their retention go, registration results stay; request rows go after 30 days")
		var days []int64
		require.NoError(t, model.DB.Model(&model.FpBudgetDay{}).Order("day_start").Pluck("day_start", &days).Error)
		assert.Equal(t, []int64{today - 399*day, today}, days)

		// The notices.
		assert.JSONEq(t, fmt.Sprintf(`{"Id":%d,"Model":"model-a","Days":11}`, f.baseline.Id),
			noticeDetail(t, NoticeBaselineAging, "baseline:"+strconv.FormatInt(f.baseline.Id, 10)))
		var bank map[string]any
		require.NoError(t, common.UnmarshalJsonStr(noticeDetail(t, NoticeBankLow, "bank:kbf:model-a"), &bank))
		assert.Equal(t, [2]any{LayerKBF, 1.0}, [2]any{bank["Layer"], bank["Eligible"]}, "one eligible KBF batch")
		assert.JSONEq(t, `{"Count":1}`, noticeDetail(t, NoticeLineupReviewPending, "lineup"))
		assert.JSONEq(t, fmt.Sprintf(`{"Pool":"e2e","Day":%q,"Tokens":10}`, BudgetDayName(today)),
			noticeDetail(t, NoticeBudgetConfirmOverdraft, "budget:e2e:"+BudgetDayName(today)))
		assert.GreaterOrEqual(t, summary.Notices, 4)

		// A second run deletes nothing more and repeats no notice.
		summary, err = RunMaintenance(ctx, now+3600)
		require.NoError(t, err)
		assert.Equal(t, [4]int64{0, 0, 0, 0}, [4]int64{summary.ProbeResultsDeleted, summary.RunRequestsDeleted, summary.BudgetDaysDeleted,
			int64(summary.Notices)})

		// The rows of a run still waiting for its audit entry are kept.
		unlogged := insert(model.FpRunKindE2E, resultCut-60, model.FpLogIndexNone, 2)
		n, err := model.DeleteFpAuditProbeResultsFinishedBefore(now-int64(s.ProbeResultRetentionDays)*day, retentionBatch)
		require.NoError(t, err)
		assert.Zero(t, n)
		n, err = model.DeleteFpRunRequestsOfRunsFinishedBefore(requestCut, retentionBatch)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Equal(t, [2]int64{2, 2}, rows(unlogged))
	})
}

// TestConfirmQueue checks EnqueueConfirmAudit (dr §10) on the configured
// database: a confirm is created once and later triggers join it, kept in
// its progress; reject and confirm_retry count against the review's cap;
// the L1/L0 flag cooldown; an e-value alarm notes its confirm; a running
// e2e run pushes the start past its window; two concurrent enqueues create
// one run; the confirm task's schedule; and the refusal on a lab instance.
func TestConfirmQueue(t *testing.T) {
	f := newAuditStartFixture(t)
	now := f.log.now.Load()
	status := func() *model.FpModelStatus {
		t.Helper()
		st, err := model.GetFpModelStatus("model-a", model.FpPathE2E)
		require.NoError(t, err)
		require.NotNil(t, st)
		return st
	}
	pending := func() []model.FpRun {
		t.Helper()
		var runs []model.FpRun
		require.NoError(t, model.DB.Where("kind = ? AND status = ?", model.FpRunKindConfirm, model.FpRunStatusPending).Order("id").Find(&runs).Error)
		return runs
	}
	enqueue := func(trigger, ref string) (int64, bool) {
		t.Helper()
		id, created, err := EnqueueConfirmAudit(ConfirmRequest{ModelKey: "model-a", Trigger: trigger, TriggerRef: ref})
		require.NoError(t, err)
		return id, created
	}
	cancelAll := func() {
		t.Helper()
		for _, r := range pending() {
			_, err := model.CancelFpRun(r.Id, AuditStopCancelled)
			require.NoError(t, err)
		}
	}
	assert.False(t, AuditTaskEnabled(model.SystemTaskTypeFingerprintConfirm), "no confirm is queued")

	id, created := enqueue(model.FpTriggerReject, "fp_runs:41")
	require.True(t, created)
	runs := pending()
	require.Len(t, runs, 1)
	run := runs[0]
	assert.Equal(t, [8]any{id, model.FpRunKindConfirm, model.FpPathE2E, "model-a", f.target.Id, model.FpTriggerReject, "fp_runs:41", int64(0)},
		[8]any{run.Id, run.Kind, run.Path, run.ModelKey, run.AuditTargetId, run.TriggerKind, run.TriggerRef, run.ConfirmOf},
		"no review is open, so the confirm addresses none")
	assert.True(t, run.ScheduledAt >= now+5*60 && run.ScheduledAt <= now+55*60, "start %d within the delay range", run.ScheduledAt-now)
	assert.Equal(t, model.FpLogIndexNone, run.LogIndex)
	assert.Equal(t, 1, status().ConfirmAttempts)
	assert.True(t, AuditTaskEnabled(model.SystemTaskTypeFingerprintConfirm), "the confirm task runs while a confirm is queued")
	assert.Equal(t, 15*time.Second, AuditTaskInterval(model.SystemTaskTypeFingerprintConfirm))

	// Later triggers join the queued run; only reject and confirm_retry
	// count, and the flag cooldown is shared by L1 and L0.
	f.log.now.Add(30)
	joined, created := enqueue(model.FpTriggerPassive, "alarm:5")
	assert.Equal(t, [2]any{id, false}, [2]any{joined, created})
	joined, created = enqueue(model.FpTriggerL0Flag, "fp_runs:42")
	assert.Equal(t, [2]any{id, false}, [2]any{joined, created})
	f.log.now.Add(3600)
	skipped, created := enqueue(model.FpTriggerL1Flag, "fp_runs:43")
	assert.Equal(t, [2]any{int64(0), false}, [2]any{skipped, created}, "an L1 flag within the cooldown of the L0 flag queues nothing")
	joined, _ = enqueue(model.FpTriggerEAlarm, "fp_runs:44")
	assert.Equal(t, id, joined)
	st := status()
	assert.Equal(t, [3]any{1, now + 30, id}, [3]any{st.ConfirmAttempts, st.L1FlagAt, st.EAlarmRunId})
	stored, err := model.GetFpRun(id)
	require.NoError(t, err)
	assert.Equal(t, []ConfirmJoin{
		{Trigger: model.FpTriggerPassive, Ref: "alarm:5", At: now + 30},
		{Trigger: model.FpTriggerL0Flag, Ref: "fp_runs:42", At: now + 30},
		{Trigger: model.FpTriggerEAlarm, Ref: "fp_runs:44", At: now + 3630},
	}, decodeAuditProgress(stored).Joined)
	f.log.now.Add(24 * 3600)
	_, created = enqueue(model.FpTriggerL1Flag, "fp_runs:45")
	assert.False(t, created, "past the cooldown the flag joins the queued confirm")
	assert.Equal(t, now+3630+24*3600, status().L1FlagAt)

	// A confirm never overlaps a running e2e run of the model.
	cancelAll()
	assert.False(t, AuditTaskEnabled(model.SystemTaskTypeFingerprintConfirm))
	now = f.log.now.Load()
	e2e := f.newRun(t, model.FpRunKindE2E, now-60)
	require.NoError(t, model.UpdateFpRun(e2e.Id, map[string]any{"status": model.FpRunStatusRunning, "window_end": now + 7200}))
	id, created = enqueue(model.FpTriggerManual, "")
	require.True(t, created)
	run = pending()[0]
	assert.Equal(t, [3]any{id, now + 7260, model.FpTriggerManual}, [3]any{run.Id, run.ScheduledAt, run.TriggerKind})
	assert.Equal(t, 1, status().ConfirmAttempts, "a manual confirm does not count against the review")
	_, err = model.CancelFpRun(e2e.Id, AuditStopCancelled)
	require.NoError(t, err)

	// A confirm_retry past the review's cap queues nothing; joining is
	// still allowed.
	st = status()
	st.ConfirmAttempts = 3
	require.NoError(t, model.DB.Model(st).Update("confirm_attempts", 3).Error)
	joined, created = enqueue(model.FpTriggerConfirmRetry, "fp_runs:46")
	assert.Equal(t, [2]any{id, false}, [2]any{joined, created})
	cancelAll()
	skipped, created = enqueue(model.FpTriggerConfirmRetry, "fp_runs:47")
	assert.Equal(t, [2]any{int64(0), false}, [2]any{skipped, created})
	assert.Empty(t, pending())
	_, created = enqueue(model.FpTriggerReject, "fp_runs:48")
	assert.True(t, created, "a new REJECT is not capped")
	assert.Equal(t, 4, status().ConfirmAttempts)
	cancelAll()

	// Two nodes enqueueing at once create one confirm: the status row lock
	// serializes them and the second joins the first.
	start := make(chan struct{})
	type outcome struct {
		id      int64
		created bool
		err     error
	}
	results := make(chan outcome, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			<-start
			id, created, err := EnqueueConfirmAudit(ConfirmRequest{ModelKey: "model-a", Trigger: model.FpTriggerReject,
				TriggerRef: "fp_runs:" + strconv.Itoa(50+i)})
			results <- outcome{id, created, err}
		})
	}
	close(start)
	wg.Wait()
	close(results)
	var ids []int64
	createdCount := 0
	for r := range results {
		require.NoError(t, r.err)
		ids = append(ids, r.id)
		if r.created {
			createdCount++
		}
	}
	require.Len(t, ids, 2)
	assert.Equal(t, [2]any{1, ids[0]}, [2]any{createdCount, ids[1]}, "one created, the other joined it")
	assert.Len(t, pending(), 1)

	// Bad requests and the lab instance are refused.
	_, _, err = EnqueueConfirmAudit(ConfirmRequest{ModelKey: "model-a", Trigger: "scheduled"})
	assert.Error(t, err)
	_, _, err = EnqueueConfirmAudit(ConfirmRequest{Trigger: model.FpTriggerManual})
	assert.Error(t, err)
	deps := *configuredDeps.Load()
	deps.E2ELabOrigin = "http://127.0.0.1:3000"
	Configure(deps)
	_, _, err = EnqueueConfirmAudit(ConfirmRequest{ModelKey: "model-a", Trigger: model.FpTriggerManual})
	assert.ErrorIs(t, err, ErrConfirmOnLabInstance)
	assert.Len(t, pending(), 1, "nothing queued on a lab instance")
	setFingerprintOptions(t, map[string]string{"enabled": "false"})
	assert.False(t, AuditTaskEnabled(model.SystemTaskTypeFingerprintConfirm), "nothing runs with the feature off")
}

// ---------------------------------------------------------------------------
// Audit runs: tick engine and finalize (dr §6.6, §7, §8)
// ---------------------------------------------------------------------------

// fakeKBFSubject finds the subject of a KBF test item in its prompt.
var fakeKBFSubject = regexp.MustCompile(`Species number (\d+)`)

// fakeLineupReply is every LINEUP reply of the fake sides.
const fakeLineupReply = "Here is the next step of the garden plan, with the beds laid out in rows."

// fakeAuditSite is the audited side of an audit: it answers each probe by
// its text, honestly (the baseline's L1 counts, the KBF reference values,
// FC answers in the reference's 3:2 mix, a signed mint) or as a substitute
// (other L1 counts, wrong KBF values, always the second FC category). From
// call failAfter on it answers 401; its first errorCalls calls answer 500
// with an error body that echoes errorEcho.
type fakeAuditSite struct {
	substitute bool
	models     []string
	failAfter  int64
	errorCalls int64
	errorEcho  string
	calls      atomic.Int64
	mu         sync.Mutex
	fcAsked    map[string]int
}

func (s *fakeAuditSite) Close() {}

func (s *fakeAuditSite) ListModels(context.Context) ([]string, FailureClass, error) {
	return s.models, FailureNone, nil
}

func (s *fakeAuditSite) Do(_ context.Context, req ProbeRequest) (ProbeResponse, error) {
	n := s.calls.Add(1)
	if s.failAfter > 0 && n >= s.failAfter {
		return ProbeResponse{Status: http.StatusUnauthorized, Error: &UpstreamError{Status: http.StatusUnauthorized, Type: "invalid_request_error", Code: "invalid_api_key"}}, nil
	}
	if n <= s.errorCalls {
		body := `{"error":{"type":"server_error","message":"upstream echoed ` + s.errorEcho + `"}}`
		return ProbeResponse{Status: http.StatusInternalServerError, Body: []byte(body), Text: s.errorEcho,
			Error: &UpstreamError{Status: http.StatusInternalServerError, Type: "server_error", Message: "upstream echoed " + s.errorEcho, Raw: body}}, nil
	}
	ok := func(text string, input int) (ProbeResponse, error) {
		return ProbeResponse{Status: 200, Text: text, FinishReason: FinishStop, Usage: fakeUsage(input, 6),
			Headers: map[string]string{"x-oneapi-request-id": fmt.Sprintf("req-%d", n)}}, nil
	}
	if req.Protocol == ProtocolOpenAIResponses {
		return ProbeResponse{Status: 200, Body: []byte(fakeMintBody), FinishReason: FinishToolCalls, Usage: fakeUsage(120, 60)}, nil
	}
	text := req.Messages[len(req.Messages)-1].Content
	for i, l1 := range probe.L1Strings {
		if text == l1.Text {
			if s.substitute {
				return ok("ok", 5+2*i)
			}
			return ok("ok", 5+i)
		}
	}
	if m := fakeKBFSubject.FindStringSubmatch(text); m != nil {
		i, _ := strconv.Atoi(m[1])
		value := 2 * (i + 10)
		if s.substitute {
			value += 8
		}
		return ok(strconv.Itoa(value), 30)
	}
	categories := map[string][2]string{"Pick a weekday. One word only.": {"Monday", "Friday"}, "Pick a colour. One word only.": {"Red", "Blue"}}
	if pair, found := categories[text]; found {
		s.mu.Lock()
		if s.fcAsked == nil {
			s.fcAsked = map[string]int{}
		}
		asked := s.fcAsked[text]
		s.fcAsked[text]++
		s.mu.Unlock()
		if s.substitute || asked%5 >= 3 {
			return ok(pair[1], 12)
		}
		return ok(pair[0], 12)
	}
	return ok(fakeLineupReply, 40)
}

// fakeAuditReference is the baseline's reference: the LINEUP replies, the
// free counts of the L0 replay (the signed item adds 50 tokens) and its
// paid replay.
type fakeAuditReference struct {
	calls, counts atomic.Int64
}

func (r *fakeAuditReference) Do(_ context.Context, req ProbeRequest) (ProbeResponse, error) {
	r.calls.Add(1)
	if req.Protocol == ProtocolOpenAIResponses {
		return ProbeResponse{Status: 200, Body: []byte(`{"status":"incomplete","output":[],"input_transformations":[]}`), FinishReason: FinishLength, Usage: fakeUsage(150, 16)}, nil
	}
	return ProbeResponse{Status: 200, Text: fakeLineupReply, FinishReason: FinishStop, Usage: fakeUsage(40, 9)}, nil
}

func (r *fakeAuditReference) CountInputTokens(_ context.Context, req ProbeRequest) (int, error) {
	r.counts.Add(1)
	if strings.Contains(string(req.RawHistory), `"reasoning"`) {
		return 150, nil
	}
	return 100, nil
}

// auditRunTest is an audit fixture whose runs go through the tick engine
// with fake sides and a fake clock: every wait of the tick advances it.
// The baseline has a discriminator, model-b, whose registration answered
// every FC question with the second category, and model-b has an active
// baseline with the same L1 vector whose calibration tells model-a from it.
type auditRunTest struct {
	*auditStartFixture
	site *fakeAuditSite
	ref  *fakeAuditReference
	ctx  context.Context
}

func newAuditRunTest(t *testing.T) *auditRunTest {
	t.Helper()
	return newAuditRunTestWith(t, nil, true)
}

// newAuditRunTestWith is newAuditRunTest under the method definition as
// edit changes it (nil for none); with openLog false the test opens the
// log itself (auditStartFixture.openLog).
func newAuditRunTestWith(t *testing.T, edit func(def *MethodDefinition), openLog bool) *auditRunTest {
	t.Helper()
	f := newAuditStartFixtureWith(t, func(def *MethodDefinition) {
		// The fixture's batches hold 3 KBF items and 2 FC questions.
		def.Thresholds.KBFMinValid, def.Thresholds.FCMinQuestions = 3, 2
		if edit != nil {
			edit(def)
		}
	})
	setFingerprintOptions(t, map[string]string{"audit_window_minutes": "30"})
	rt := &auditRunTest{auditStartFixture: f, site: &fakeAuditSite{models: []string{"public-a", "public-b"}}, ref: &fakeAuditReference{}, ctx: context.Background()}

	const registrationRun, discRef = int64(4242), int64(55)
	counts := map[string]any{}
	var results []model.FpProbeResult
	for _, id := range f.fc {
		row, err := model.GetFpProbeBatchByBatchID(id)
		require.NoError(t, err)
		content, err := OpenBatch(row)
		require.NoError(t, err)
		questions, err := content.FCQuestions()
		require.NoError(t, err)
		for _, q := range questions {
			counts[q.ID] = []int{30, 20, 0}
			for range 10 {
				results = append(results, model.FpProbeResult{RunId: registrationRun, Layer: LayerFC, Source: sourceSubstitute + "disc_55",
					ProbeId: q.ID, Valid: true, Category: q.Categories[1]})
			}
		}
	}
	require.NoError(t, model.InsertFpProbeResults(model.DB, results))
	discVector := map[string]int{}
	for i, s := range probe.L1Strings {
		discVector[s.ID] = 5 + 2*i
	}
	f.data["fc"].(map[string]any)["counts"] = counts
	f.data["run_id"] = registrationRun
	f.data["discriminators"] = []any{map[string]any{"reference_id": discRef, "model_key": "model-b", "vendor": VendorOpenAI,
		"source_type": SourceTypeOfficial, "g1": 0.9, "g1_answers": 60, "l1": map[string]any{"method": "count_endpoint", "family": "fam-b", "vector": discVector}}}
	f.setData(t, f.data)
	require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, map[string]any{"calibration": `{"distinguish":{"model-b":1}}`}))
	otherData := testBaselineData(t, "model-b")
	otherData["l1"] = map[string]any{"method": "count_endpoint", "family": "fam-b", "vector": discVector}
	other := &model.FpBaseline{ModelKey: "model-b", SourceType: SourceTypeOfficial, ReferenceId: discRef, MethodVersion: f.version,
		CapturedAt: logTestNow - 500, Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, otherData)),
		Calibration: model.LongText(`{"distinguish":{"model-a":1}}`), LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, other))
	if openLog {
		f.openLog(t)
	}

	deps := *configuredDeps.Load()
	deps.NewExecutor = func(*model.FpReference) (ProbeExecutor, error) { return rt.ref, nil }
	Configure(deps)
	previousSleep, previousExecutor := auditSleep, newAuditedExecutor
	auditSleep = func(ctx context.Context, d time.Duration) error {
		if secs := int64(math.Ceil(d.Seconds())); secs > 0 {
			f.log.now.Add(secs)
		}
		return ctx.Err()
	}
	newAuditedExecutor = func(*model.FpAuditAccount, *operation_setting.FingerprintSetting, Deps, ClientProfile) (auditedExecutor, E2ETarget, error) {
		return rt.site, E2ETarget{Origin: "https://api.example.com"}, nil
	}
	t.Cleanup(func() { auditSleep, newAuditedExecutor = previousSleep, previousExecutor })
	return rt
}

// run reads a run.
func (rt *auditRunTest) run(t *testing.T, id int64) *model.FpRun {
	t.Helper()
	run, err := model.GetFpRun(id)
	require.NoError(t, err)
	return run
}

// tick runs one tick of kind and then lets a minute pass, as the system
// task's schedule does.
func (rt *auditRunTest) tick(t *testing.T, kind string) TickSummary {
	t.Helper()
	summary, err := RunAuditTick(rt.ctx, kind, nil)
	require.NoError(t, err)
	rt.log.now.Add(60)
	return summary
}

// runToEnd ticks until the run is no longer running and sums the ticks.
func (rt *auditRunTest) runToEnd(t *testing.T, kind string, id int64) TickSummary {
	t.Helper()
	total := TickSummary{Kind: kind}
	for range 40 {
		s := rt.tick(t, kind)
		total.RunsStarted += s.RunsStarted
		total.SlotsSent += s.SlotsSent
		total.SlotsAnswered += s.SlotsAnswered
		total.RunsFinalized += s.RunsFinalized
		total.Stops += s.Stops
		total.Errors += s.Errors
		if run := rt.run(t, id); run.Status != model.FpRunStatusPending && run.Status != model.FpRunStatusRunning {
			return total
		}
	}
	require.FailNow(t, "the run did not finish", "run %d", id)
	return total
}

// record reads a run's AuditRecord.
func (rt *auditRunTest) record(t *testing.T, run *model.FpRun) AuditRecord {
	t.Helper()
	var record AuditRecord
	require.NoError(t, common.UnmarshalJsonStr(string(run.LayerResults), &record))
	return record
}

// claimPlanned claims a planned slot of layer of a run for its next attempt,
// as a worker does before it sends, and returns the row as it was.
func (rt *auditRunTest) claimPlanned(t *testing.T, runID int64, layer string) model.FpRunRequest {
	t.Helper()
	rows, err := model.ListFpRunRequests(runID)
	require.NoError(t, err)
	for _, r := range rows {
		if r.ParentSeq == 0 && !r.Conditional && r.Status == model.FpRunRequestStatusPlanned && r.Layer == layer {
			claimed, err := model.ClaimFpRunRequest(model.DB, r.Id, r.Attempts+1, rt.log.now.Load())
			require.NoError(t, err)
			require.True(t, claimed)
			return r
		}
	}
	require.FailNow(t, "no planned slot", "run %d layer %s", runID, layer)
	return model.FpRunRequest{}
}

// pipeline records in runs the runs the post-audit pipeline is called for
// until the test ends.
func (rt *auditRunTest) pipeline(t *testing.T, runs *[]int64) {
	t.Helper()
	previous := afterAudit
	afterAudit = func(_ context.Context, runID int64) error {
		*runs = append(*runs, runID)
		return nil
	}
	t.Cleanup(func() { afterAudit = previous })
}

// auditEntries are the audit entries of a run.
func auditEntries(t *testing.T, runID int64) []AuditBody {
	t.Helper()
	var bodies []AuditBody
	for _, e := range requireLogConsistent(t) {
		if e.Type == string(LogEntryAudit) && e.Subject == "run:"+strconv.FormatInt(runID, 10) {
			bodies = append(bodies, logEntryBody[AuditBody](t, e))
		}
	}
	return bodies
}

// requireSettled checks that a finished run is settled and left no row
// planned or sent, and that its usage columns (tokens and USD, audited and
// reference) are the sum of its rows' charges.
func requireSettled(t *testing.T, run *model.FpRun) []model.FpRunRequest {
	t.Helper()
	assert.Positive(t, run.SettledAt, "run %d is settled", run.Id)
	rows, err := model.ListFpRunRequests(run.Id)
	require.NoError(t, err)
	var audited, reference int64
	var auditedUSD, referenceUSD float64
	for _, r := range rows {
		assert.NotContains(t, []string{model.FpRunRequestStatusPlanned, model.FpRunRequestStatusSent}, r.Status, "row %d/%d", r.ParentSeq, r.Seq)
		if r.SlotRole == model.FpSlotRoleReference {
			reference += r.InputTokens + r.OutputTokens
			referenceUSD += r.CostUsd
		} else {
			audited += r.InputTokens + r.OutputTokens
			auditedUSD += r.CostUsd
		}
	}
	assert.Equal(t, [2]int64{audited, reference}, [2]int64{run.TokensUsed, run.RefTokensUsed}, "the run's usage is its rows' charges")
	assert.InDelta(t, auditedUSD, run.CostEstimate, 1e-9, "the run's audited USD is its rows'")
	assert.InDelta(t, referenceUSD, run.RefCostUsd, 1e-9, "the run's reference USD is its rows'")
	return rows
}

// TestAuditRunEndToEnd runs audits through the tick engine with fake sides
// on the configured database (dr §6.6-§8): the start, every slot claimed
// before it is sent and charged after, the compound LINEUP and L0 slots,
// the finalize with its judgement, flags, attribution and mix, one audit
// entry per run (a second finalize appends nothing), the confirm of a
// REJECT, stops at the first tick and mid-run, a slot left sent by a crash,
// three failed finalizes and their replay, a lab run without an entry, and
// two concurrent ticks that send each slot once and finalize the run once.
func TestAuditRunEndToEnd(t *testing.T) {
	t.Run("honest", func(t *testing.T) {
		rt := newAuditRunTest(t)
		var piped []int64
		rt.pipeline(t, &piped)
		start := rt.log.now.Load()
		created := rt.newRun(t, model.FpRunKindE2E, start)
		total := rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		assert.Equal(t, [3]int{1, 1, 0}, [3]int{total.RunsStarted, total.RunsFinalized, total.Stops})
		assert.Equal(t, []int64{created.Id}, piped, "the post-audit pipeline ran once, after the finalize")

		run := rt.run(t, created.Id)
		assert.Equal(t, [4]any{model.FpRunStatusSucceeded, judge.ResultPass, "valid_layers", 2},
			[4]any{run.Status, run.Result, run.DecisionReason, run.ValidLayers})
		assert.Greater(t, run.PAudit, 0.01)
		assert.Equal(t, "", run.BhState, "set by the post-audit pipeline")
		assert.JSONEq(t, `[]`, run.PurityFlags)
		assert.Empty(t, run.Attribution, "only a REJECT is attributed")
		assert.Empty(t, run.Error)
		rows := requireSettled(t, run)

		record := rt.record(t, run)
		require.NotNil(t, record.L1)
		assert.Equal(t, judge.L1Consistent, record.L1.Result.Outcome)
		assert.Len(t, record.L1.Rounds, 3)
		require.NotNil(t, record.KBF)
		assert.Equal(t, [3]int{3, 0, 3}, [3]int{record.KBF.Result.N, record.KBF.Result.K, record.KBF.Round2Valid})
		require.NotNil(t, record.FC)
		assert.Equal(t, 2, record.FC.Result.Questions)
		require.NotNil(t, record.Lineup)
		assert.Equal(t, [3]any{AuditModeAdvisory, 4, 0}, [3]any{record.Lineup.Evidence, record.Lineup.Result.K, record.Lineup.Result.Invalid})
		require.Len(t, record.Lineup.Turns, 4)
		for _, turn := range record.Lineup.Turns {
			assert.True(t, turn.Valid, "%+v", turn)
			assert.Len(t, turn.ReplySHA256, 5)
			assert.Len(t, turn.Scores, 5)
			assert.True(t, turn.U > 0 && turn.U <= 1)
		}
		require.NotNil(t, record.L0)
		assert.Equal(t, [3]any{string(probe.L0Verified), 150, 100}, [3]any{record.L0.Verdict, record.L0.Check.TokensWithBlock, record.L0.Check.TokensWithoutBlock})
		assert.Equal(t, AuditRequestStats{Planned: 49, Sent: 49, Answered: 49, Children: 4*4 + 2}, record.Requests,
			"the spare turn was not needed; 16 LINEUP reference calls and the two L0 counts")
		assert.Equal(t, judge.Decision{Result: judge.ResultPass, PAudit: run.PAudit, HardEvidence: []string{}, ValidLayers: 2, Reason: "valid_layers"}, record.Decision)
		assert.Contains(t, record.Notes, noteUsageInconsistentOff)
		assert.NotEmpty(t, record.ClientProfile)
		assert.NotContains(t, string(run.LayerResults), "garden plan", "no reply text is stored")

		audited := int64(0)
		for _, r := range rows {
			if r.SlotRole != model.FpSlotRoleReference {
				audited += int64(r.Attempts)
				if r.Attempts > 0 {
					assert.Positive(t, r.CostUsd, "row %d/%d is charged", r.ParentSeq, r.Seq)
				}
			}
			if r.ParentSeq == 0 && r.Status == model.FpRunRequestStatusAnswered {
				assert.Positive(t, r.ResultId, "row %d links its result", r.Seq)
				if r.Layer != LayerL0 {
					assert.True(t, strings.HasPrefix(r.SiteRequestId, "req-"), "row %d keeps the site's request id", r.Seq)
				}
			}
		}
		assert.Equal(t, rt.site.calls.Load(), audited, "each attempt sent once")
		assert.Equal(t, int64(run.ProbesSent), audited)
		assert.Equal(t, [2]int64{16, 2}, [2]int64{rt.ref.calls.Load(), rt.ref.counts.Load()}, "no paid replay: the item added tokens")
		// Each reference call has its child row with its own charge: a
		// LINEUP reference reply (40 in, 9 out) at the reference price of 2
		// and 8 USD per million, an L0 count nothing.
		children := map[string]int{}
		for _, r := range rows {
			if r.SlotRole != model.FpSlotRoleReference {
				continue
			}
			children[r.Layer]++
			charge := [4]any{r.Status, r.InputTokens, r.OutputTokens, r.Attempts}
			switch r.Layer {
			case LayerLineup:
				assert.Equal(t, [4]any{model.FpRunRequestStatusAnswered, int64(40), int64(9), 1}, charge, "row %d/%d", r.ParentSeq, r.Seq)
				assert.InDelta(t, (40*2+9*8)/1e6, r.CostUsd, 1e-12, "row %d/%d", r.ParentSeq, r.Seq)
			case LayerL0:
				assert.Equal(t, [4]any{model.FpRunRequestStatusAnswered, int64(0), int64(0), 1}, charge, "row %d/%d", r.ParentSeq, r.Seq)
				assert.Zero(t, r.CostUsd)
			}
		}
		assert.Equal(t, map[string]int{LayerLineup: 16, LayerL0: 2}, children)
		assert.InDelta(t, 16*(40*2+9*8)/1e6, run.RefCostUsd, 1e-9, "the reference spend is the child rows'")

		bodies := auditEntries(t, run.Id)
		require.Len(t, bodies, 1)
		body := bodies[0]
		assert.Equal(t, run.LogIndex, func() int64 {
			entries, err := model.ListFpLogEntries(model.FpLogEntryFilter{Type: string(LogEntryAudit)}, 0, 0)
			require.NoError(t, err)
			return entries[len(entries)-1].LogIndex
		}())
		assert.Equal(t, [5]any{judge.ResultPass, "valid_layers", "", model.FpNetworkPolicyPublic, run.ProbesSent},
			[5]any{body.Result, body.DecisionReason, body.AbortReason, body.NetworkPolicy, body.ProbesSent})
		require.NotNil(t, body.PAudit)
		assert.Empty(t, body.PurityFlags)
		assert.Empty(t, body.ChannelLabel)
		layers := map[string]string{}
		for _, l := range body.Layers {
			layers[l.Layer] = l.Role
		}
		assert.Equal(t, map[string]string{LayerKBF: AuditModeScored, LayerFC: AuditModeScored, LayerLineup: AuditModeAdvisory,
			LayerL1: AuditModeFlagOnly, LayerL0: AuditModeFlagOnly}, layers)
		results, err := model.ListFpProbeResults(run.Id, "", sourceAudited)
		require.NoError(t, err)
		digest, err := ProbeResultsRoot(results)
		require.NoError(t, err)
		assert.Equal(t, digest, body.Results)
		assert.Equal(t, 49, body.Results.Count, "one result per answered slot")
		for _, res := range results {
			if res.Layer == LayerL0 {
				// The check is no answer: the usage flags never count it.
				assert.Equal(t, [4]int{model.FpTokensMissing, model.FpTokensMissing, model.FpTokensMissing, model.FpTokensMissing},
					[4]int{res.InputTokens, res.OutputTokens, res.CachedTokens, res.ReasoningTokens})
			}
		}

		// A second finalize, and another tick, append nothing.
		require.NoError(t, FinalizeAuditRun(rt.ctx, run.Id))
		rt.tick(t, model.FpRunKindE2E)
		assert.Len(t, auditEntries(t, run.Id), 1)
		assert.Equal(t, run.LogIndex, rt.run(t, run.Id).LogIndex)
	})

	t.Run("substitute and its confirm", func(t *testing.T) {
		rt := newAuditRunTest(t)
		rt.site.substitute = true
		created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		run := rt.run(t, created.Id)
		assert.Equal(t, [3]any{model.FpRunStatusSucceeded, judge.ResultReject, "p_audit_below_alpha"}, [3]any{run.Status, run.Result, run.DecisionReason})
		assert.Less(t, run.PAudit, 0.01)
		requireSettled(t, run)
		record := rt.record(t, run)
		assert.Equal(t, judge.L1Mismatch, record.L1.Result.Outcome)
		assert.Empty(t, record.Decision.HardEvidence, "L1 is flag_only")
		assert.Equal(t, [2]int{3, 3}, [2]int{record.KBF.Result.N, record.KBF.Result.K})

		var flags []RunPurityFlag
		require.NoError(t, common.UnmarshalJsonStr(run.PurityFlags, &flags))
		names := map[string]RunPurityFlag{}
		for _, f := range flags {
			names[f.Name] = f
			assert.Equal(t, purityFlagSourceAudit, f.Source)
		}
		require.Contains(t, names, FlagL1Mismatch)
		assert.Equal(t, "model-b", names[FlagL1Mismatch].Detail, "the compatible tokenizer")
		require.Contains(t, names, FlagMixedRouting)
		assert.Equal(t, 1.0, *names[FlagMixedRouting].Value)
		assert.Positive(t, *names[FlagMixedRouting].Lo)
		assert.Len(t, flags, 2)

		var attribution runAttribution
		require.NoError(t, common.UnmarshalJsonStr(run.Attribution, &attribution))
		assert.Equal(t, [3]any{"model-b", true, []string{"model-a", "model-b"}}, [3]any{attribution.Top, attribution.OK, attribution.Library})
		assert.Greater(t, attribution.Posterior["model-b"], 0.95)
		var mix MixPublic
		require.NoError(t, common.UnmarshalJsonStr(run.MixEstimate, &mix))
		require.NotNil(t, mix.Eps)
		assert.Equal(t, [2]any{mixG1Attributed, 1.0}, [2]any{mix.G1Source, *mix.Eps})

		bodies := auditEntries(t, run.Id)
		require.Len(t, bodies, 1)
		require.NotNil(t, bodies[0].Attribution)
		assert.Equal(t, "model-b", *bodies[0].Attribution)
		require.NotNil(t, bodies[0].Mix)
		assert.Equal(t, []PurityFlag{{Flag: FlagL1Mismatch}, {Flag: FlagMixedRouting, Value: 1.0}}, bodies[0].PurityFlags)

		// The confirm of the REJECT runs on the confirm tick, on other
		// batches and without LINEUP, and its entry cites the run.
		confirm := rt.newRun(t, model.FpRunKindConfirm, rt.log.now.Load())
		require.NoError(t, model.UpdateFpRun(confirm.Id, map[string]any{"confirm_of": run.Id}))
		total := rt.runToEnd(t, model.FpRunKindConfirm, confirm.Id)
		assert.Equal(t, 1, total.RunsFinalized)
		done := rt.run(t, confirm.Id)
		assert.Equal(t, [3]any{model.FpRunStatusSucceeded, judge.ResultReject, model.FpBudgetLineConfirm}, [3]any{done.Status, done.Result, done.BudgetLine})
		assert.Nil(t, rt.record(t, done).Lineup)
		confirmBodies := auditEntries(t, confirm.Id)
		require.Len(t, confirmBodies, 1)
		assert.Equal(t, [2]any{model.FpRunKindConfirm, run.LogIndex}, [2]any{confirmBodies[0].Kind, confirmBodies[0].ConfirmOfLogIndex})
	})

	t.Run("stops", func(t *testing.T) {
		rt := newAuditRunTest(t)
		notices := func(kind string) int64 {
			var n int64
			require.NoError(t, model.DB.Model(&model.FpAdminNotice{}).Where("kind = ?", kind).Count(&n).Error)
			return n
		}

		// The site does not list the model: the first tick stops the run
		// before any probe, so it is finalized without an entry.
		rt.site.models = []string{"public-b"}
		first := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		s := rt.tick(t, model.FpRunKindE2E)
		assert.Equal(t, [4]int{1, 0, 1, 1}, [4]int{s.RunsStarted, s.SlotsSent, s.Stops, s.RunsFinalized})
		run := rt.run(t, first.Id)
		assert.Equal(t, [5]any{model.FpRunStatusFailed, judge.ResultInconclusive, AuditStopModelUnavailable, model.FpLogIndexNone, 0},
			[5]any{run.Status, run.Result, run.DecisionReason, run.LogIndex, run.ProbesSent})
		assert.Equal(t, string(FailureModelUnavailable), run.Error)
		assert.Equal(t, model.FpBHStateNone, run.BhState)
		assert.Equal(t, AuditStopModelUnavailable, rt.record(t, run).Stop)
		requireSettled(t, run)
		assert.Empty(t, auditEntries(t, run.Id))
		assert.Equal(t, int64(1), notices(NoticeModelUnavailable))

		// A 401 mid-run stops it: no further slot is sent, the rest are
		// skipped, and the run is logged with its abort reason.
		rt.site.models = []string{"public-a"}
		rt.site.failAfter = 12
		second := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		rt.runToEnd(t, model.FpRunKindE2E, second.Id)
		run = rt.run(t, second.Id)
		assert.Equal(t, [4]any{model.FpRunStatusFailed, judge.ResultInconclusive, AuditStopAccountUnauthorized, "account_unauthorized 401"},
			[4]any{run.Status, run.Result, run.DecisionReason, run.Error})
		rows := requireSettled(t, run)
		skipped := 0
		for _, r := range rows {
			if r.Status == model.FpRunRequestStatusSkipped {
				skipped++
			}
		}
		assert.Positive(t, skipped)
		assert.LessOrEqual(t, rt.site.calls.Load(), int64(12+8), "at most the in-flight slots after the stop")
		bodies := auditEntries(t, run.Id)
		require.Len(t, bodies, 1)
		assert.Equal(t, [3]any{AuditStopAccountUnauthorized, AuditStopAccountUnauthorized, (*float64)(nil)},
			[3]any{bodies[0].DecisionReason, bodies[0].AbortReason, bodies[0].PAudit})
		assert.Equal(t, int64(1), notices(NoticeAuditAccountUnauthorized), "one notice per stop")
	})

	t.Run("a slot left sent by a crash", func(t *testing.T) {
		rt := newAuditRunTest(t)
		now := rt.log.now.Load()
		created := rt.newRun(t, model.FpRunKindE2E, now)
		out, err := StartAuditRun(rt.ctx, created.Id, now)
		require.NoError(t, err)
		require.True(t, out.Started)
		slot := rt.claimPlanned(t, created.Id, LayerL1)
		rt.log.now.Add(int64(operation_setting.GetFingerprintSetting().AuditRequestTimeoutSeconds) + auditStaleExtraSeconds + 1)

		rt.tick(t, model.FpRunKindE2E)
		var recovered model.FpRunRequest
		require.NoError(t, model.DB.First(&recovered, slot.Id).Error)
		assert.True(t, recovered.Estimated, "charged the worst case")
		assert.Equal(t, [2]any{2, model.FpRunRequestStatusAnswered}, [2]any{recovered.Attempts, recovered.Status}, "planned again and sent once more")
		// The lost attempt is charged at least the worst case's fixed input
		// overhead (64 + 16 per message), on top of the answer's 5+i tokens.
		assert.GreaterOrEqual(t, recovered.InputTokens, int64(64+16+5))
		rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		run := rt.run(t, created.Id)
		assert.Equal(t, judge.ResultPass, run.Result)
		attempts := int64(0)
		for _, r := range requireSettled(t, run) {
			if r.SlotRole != model.FpSlotRoleReference {
				attempts += int64(r.Attempts)
			}
		}
		assert.Equal(t, rt.site.calls.Load()+1, attempts, "every attempt but the lost one reached the site once")
	})

	t.Run("three failed finalizes", func(t *testing.T) {
		rt := newAuditRunTest(t)
		created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		rt.tick(t, model.FpRunKindE2E)
		require.Positive(t, rt.run(t, created.Id).ProbesSent)
		// A slot is in flight when the record breaks: the failed run
		// charges it the least estimate at the reference's price.
		lost := rt.claimPlanned(t, created.Id, LayerKBF)
		require.NoError(t, model.UpdateFpRun(created.Id, map[string]any{"layer_results": "{"}))
		for i := range auditFinalizeMaxFailures {
			s := rt.tick(t, model.FpRunKindE2E)
			assert.Zero(t, s.RunsFinalized, "tick %d", i)
			assert.Positive(t, s.Errors, "tick %d", i)
		}
		run := rt.run(t, created.Id)
		assert.Equal(t, [4]any{model.FpRunStatusFailed, judge.ResultInconclusive, AuditStopInternalError, model.FpLogIndexNone},
			[4]any{run.Status, run.Result, run.DecisionReason, run.LogIndex})
		for _, r := range requireSettled(t, run) {
			if r.Id == lost.Id {
				assert.Equal(t, [3]any{model.FpRunRequestStatusFailed, string(failureInterrupted), true}, [3]any{r.Status, r.FailureClass, r.Estimated})
				assert.Positive(t, r.CostUsd)
			}
		}
		assert.Empty(t, auditEntries(t, run.Id))

		// The maintenance replay logs it with its stored columns, once.
		summary, err := RunMaintenance(rt.ctx, rt.log.now.Load())
		require.NoError(t, err)
		assert.Equal(t, 1, summary.RunsLogged)
		summary, err = RunMaintenance(rt.ctx, rt.log.now.Load())
		require.NoError(t, err)
		assert.Zero(t, summary.RunsLogged)
		require.NoError(t, FinalizeAuditRun(rt.ctx, run.Id))
		bodies := auditEntries(t, run.Id)
		require.Len(t, bodies, 1)
		assert.Equal(t, [2]string{AuditStopInternalError, AuditStopInternalError}, [2]string{bodies[0].DecisionReason, bodies[0].AbortReason})
		assert.Equal(t, model.FpRunStatusFailed, rt.run(t, run.Id).Status)
	})

	t.Run("lab run", func(t *testing.T) {
		rt := newAuditRunTest(t)
		var piped []int64
		rt.pipeline(t, &piped)
		now := rt.log.now.Load()
		created := rt.newRun(t, model.FpRunKindE2E, now)
		out, err := StartAuditRun(rt.ctx, created.Id, now)
		require.NoError(t, err)
		require.True(t, out.Started)
		require.NoError(t, model.UpdateFpRun(created.Id, map[string]any{"network_policy": model.FpNetworkPolicyLab}))
		rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		run := rt.run(t, created.Id)
		assert.Equal(t, [3]any{model.FpRunStatusSucceeded, judge.ResultPass, model.FpLogIndexNone}, [3]any{run.Status, run.Result, run.LogIndex})
		requireSettled(t, run)
		assert.Empty(t, auditEntries(t, run.Id), "a lab run is never logged as an audit")
		// No model status: the post-audit pipeline never sees a lab run, so
		// the status row its start locked holds nothing of it.
		assert.Empty(t, piped)
		var statuses []model.FpModelStatus
		require.NoError(t, model.DB.Where("model_key = ?", run.ModelKey).Find(&statuses).Error)
		for _, st := range statuses {
			assert.Equal(t, [4]any{"", int64(0), 0, ""}, [4]any{st.State, st.LastRunAt, st.Runs7d, st.Layers}, "status %s", st.Path)
		}
	})

	t.Run("first-tick stops", func(t *testing.T) {
		// dr §21: a tampered account row or a reference channel in a user
		// group stops the run at its first tick, before any probe: no
		// entry, one notice.
		for _, c := range []struct {
			name, stop, notice string
			setup              func(t *testing.T, rt *auditRunTest)
		}{
			{"tampered account", AuditStopAccountTampered, NoticeAuditAccountTampered, func(t *testing.T, rt *auditRunTest) {
				previous := newAuditedExecutor
				newAuditedExecutor = func(acc *model.FpAuditAccount, _ *operation_setting.FingerprintSetting, _ Deps, _ ClientProfile) (auditedExecutor, E2ETarget, error) {
					// The account's user row no longer matches: the row
					// check refuses it.
					return nil, E2ETarget{Origin: "https://api.example.com"}, CheckAuditAccountRows(&model.FpAuditAccount{Id: acc.Id}, "")
				}
				t.Cleanup(func() { newAuditedExecutor = previous })
			}},
			{"reference channel in a user group", AuditStopReferenceGroupLeak, NoticeReferenceGroupLeak, func(t *testing.T, rt *auditRunTest) {
				require.NoError(t, model.DB.Create(&model.Channel{Id: 77, Type: constant.ChannelTypeOpenAI, Name: "ref-leak", Key: "sk-channel",
					Group: "default", Status: common.ChannelStatusEnabled}).Error)
				require.NoError(t, model.DB.Model(&model.FpReference{}).Where("id = ?", rt.reference.Id).Update("channel_id", 77).Error)
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				rt := newAuditRunTest(t)
				c.setup(t, rt)
				created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
				s := rt.tick(t, model.FpRunKindE2E)
				assert.Equal(t, [4]int{1, 0, 1, 1}, [4]int{s.RunsStarted, s.SlotsSent, s.Stops, s.RunsFinalized})
				run := rt.run(t, created.Id)
				assert.Equal(t, [5]any{model.FpRunStatusFailed, judge.ResultInconclusive, c.stop, model.FpLogIndexNone, 0},
					[5]any{run.Status, run.Result, run.DecisionReason, run.LogIndex, run.ProbesSent})
				assert.Equal(t, c.stop, rt.record(t, run).Stop)
				requireSettled(t, run)
				assert.Zero(t, rt.site.calls.Load())
				assert.Empty(t, auditEntries(t, run.Id))
				var notices int64
				require.NoError(t, model.DB.Model(&model.FpAdminNotice{}).Where("kind = ?", c.notice).Count(&notices).Error)
				assert.Equal(t, int64(1), notices)
			})
		}
	})

	t.Run("an upstream error body", func(t *testing.T) {
		// dr §21: an error body that echoes a marker reaches no column of
		// the runner's tables and no server log line.
		rt := newAuditRunTest(t)
		logs := captureServerLogs(t)
		const marker = "fp-echo-marker-5c1e9a"
		rt.site.errorCalls, rt.site.errorEcho = 12, marker
		created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		run := rt.run(t, created.Id)
		rows := requireSettled(t, run)
		retried := 0
		for _, r := range rows {
			if r.ParentSeq == 0 && r.Attempts > 1 {
				retried++
			}
		}
		assert.Positive(t, retried, "the 500 answers were retried")
		assert.Len(t, auditEntries(t, run.Id), 1)
		for _, table := range []string{"fp_runs", "fp_run_requests", "fp_probe_results", "fp_log_entries", "fp_admin_notices"} {
			var records []map[string]any
			require.NoError(t, model.DB.Table(table).Find(&records).Error)
			for _, record := range records {
				for column, value := range record {
					text := ""
					switch v := value.(type) {
					case string:
						text = v
					case []byte:
						text = string(v)
					}
					assert.NotContains(t, text, marker, "%s.%s", table, column)
				}
			}
		}
		assert.NotContains(t, logs.String(), marker)
	})

	t.Run("finalize from outside the tick", func(t *testing.T) {
		rt := newAuditRunTest(t)
		created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		rt.tick(t, model.FpRunKindE2E)
		require.Equal(t, model.FpRunStatusRunning, rt.run(t, created.Id).Status)

		// A running run that is still sending is not judged from part of
		// its slots.
		require.ErrorIs(t, FinalizeAuditRun(rt.ctx, created.Id), ErrAuditRunIncomplete)
		run := rt.run(t, created.Id)
		assert.Equal(t, [3]any{model.FpRunStatusRunning, "", int64(0)}, [3]any{run.Status, run.Result, run.SettledAt})
		require.Error(t, FinalizeAuditRunStopped(rt.ctx, created.Id, ""), "a stopped finalize needs its reason")

		// A slot was in flight when its worker died; the orphan sweep
		// finalizes the run as interrupted (dr §11 step 3): the slot is
		// charged its worst case and counted, the rest are skipped, and the
		// run is logged with the stop as its abort reason.
		lost := rt.claimPlanned(t, created.Id, LayerKBF)
		require.NoError(t, FinalizeAuditRunStopped(rt.ctx, created.Id, AuditStopInterrupted))

		run = rt.run(t, created.Id)
		assert.Equal(t, [4]any{model.FpRunStatusFailed, judge.ResultInconclusive, AuditStopInterrupted, AuditStopInterrupted},
			[4]any{run.Status, run.Result, run.DecisionReason, run.Error})
		assert.Equal(t, AuditStopInterrupted, rt.record(t, run).Stop)
		rows := requireSettled(t, run)
		attempts, skipped := int64(0), 0
		for _, r := range rows {
			if r.SlotRole != model.FpSlotRoleReference {
				attempts += int64(r.Attempts)
			}
			if r.Status == model.FpRunRequestStatusSkipped {
				skipped++
			}
			if r.Id == lost.Id {
				assert.Equal(t, [3]any{model.FpRunRequestStatusFailed, string(failureInterrupted), true}, [3]any{r.Status, r.FailureClass, r.Estimated})
				assert.Positive(t, r.CostUsd, "charged its worst case")
			}
		}
		assert.Positive(t, skipped)
		assert.Equal(t, [2]int64{attempts, rt.site.calls.Load() + 1}, [2]int64{int64(run.ProbesSent), attempts}, "the lost attempt counts as sent")
		bodies := auditEntries(t, run.Id)
		require.Len(t, bodies, 1)
		assert.Equal(t, [2]any{AuditStopInterrupted, run.ProbesSent}, [2]any{bodies[0].AbortReason, bodies[0].ProbesSent})

		// Again, by either path: nothing more.
		require.NoError(t, FinalizeAuditRunStopped(rt.ctx, created.Id, AuditStopInterrupted))
		require.NoError(t, FinalizeAuditRun(rt.ctx, created.Id))
		assert.Len(t, auditEntries(t, run.Id), 1)
		assert.Equal(t, run.SettledAt, rt.run(t, created.Id).SettledAt)
	})

	t.Run("root cancels running runs", func(t *testing.T) {
		rt := newAuditRunTest(t)
		now := rt.log.now.Load()
		inFlight := rt.newRun(t, model.FpRunKindE2E, now)
		settled := rt.newRun(t, model.FpRunKindE2E, now)
		for _, run := range []*model.FpRun{inFlight, settled} {
			out, err := StartAuditRun(rt.ctx, run.Id, now)
			require.NoError(t, err)
			require.True(t, out.Started)
		}
		rt.tick(t, model.FpRunKindE2E)
		for _, run := range []*model.FpRun{inFlight, settled} {
			require.Positive(t, rt.run(t, run.Id).ProbesSent)
		}
		// One run has a slot in flight when root cancels it; the other was
		// already settled before its finalize. Both are still judged,
		// settled once and logged once.
		lost := rt.claimPlanned(t, inFlight.Id, LayerFC)
		for _, run := range []*model.FpRun{inFlight, settled} {
			cancelled, err := model.CancelFpRun(run.Id, "root")
			require.NoError(t, err)
			require.True(t, cancelled)
		}
		require.NoError(t, model.DB.Transaction(func(tx *gorm.DB) error {
			_, err := SettleRun(tx, settled.Id, rt.log.now.Load())
			return err
		}))
		settledAt := rt.run(t, settled.Id).SettledAt
		require.Positive(t, settledAt)
		callsBefore := rt.site.calls.Load()

		s := rt.tick(t, model.FpRunKindE2E)
		assert.Equal(t, [2]int{2, 0}, [2]int{s.RunsFinalized, s.SlotsSent})
		assert.Equal(t, callsBefore, rt.site.calls.Load(), "a cancelled run sends nothing more")
		for _, created := range []*model.FpRun{inFlight, settled} {
			run := rt.run(t, created.Id)
			assert.Equal(t, [3]any{model.FpRunStatusCancelled, judge.ResultInconclusive, AuditStopCancelled}, [3]any{run.Status, run.Result, run.DecisionReason})
			assert.Equal(t, AuditStopCancelled, rt.record(t, run).Stop)
			bodies := auditEntries(t, run.Id)
			require.Len(t, bodies, 1)
			assert.Equal(t, [2]any{AuditStopCancelled, run.ProbesSent}, [2]any{bodies[0].AbortReason, bodies[0].ProbesSent})
			if created == settled {
				assert.Equal(t, settledAt, run.SettledAt, "settled once")
				continue
			}
			attempts := int64(0)
			for _, r := range requireSettled(t, run) {
				if r.SlotRole != model.FpSlotRoleReference {
					attempts += int64(r.Attempts)
				}
				if r.Id == lost.Id {
					assert.Equal(t, [3]any{model.FpRunRequestStatusFailed, string(failureInterrupted), true}, [3]any{r.Status, r.FailureClass, r.Estimated})
				}
			}
			assert.Equal(t, int64(run.ProbesSent), attempts, "the slot in flight counts as sent")
		}
		s = rt.tick(t, model.FpRunKindE2E)
		assert.Zero(t, s.RunsFinalized)
		assert.Len(t, auditEntries(t, inFlight.Id), 1)
		assert.Len(t, auditEntries(t, settled.Id), 1)
	})

	t.Run("a child left planned by a lost worker", func(t *testing.T) {
		// A further call of a compound slot planned for a retry whose worker
		// died fails once its retry is long past due, so the run does not
		// wait for its window's grace (40 ticks end before it).
		rt := newAuditRunTest(t)
		now := rt.log.now.Load()
		created := rt.newRun(t, model.FpRunKindE2E, now)
		out, err := StartAuditRun(rt.ctx, created.Id, now)
		require.NoError(t, err)
		require.True(t, out.Started)
		rows, err := model.ListFpRunRequests(created.Id)
		require.NoError(t, err)
		var parent model.FpRunRequest
		for _, r := range rows {
			if r.Layer == LayerLineup && !r.Conditional {
				parent = r
				break
			}
		}
		require.NotZero(t, parent.Id)
		child := &model.FpRunRequest{RunId: created.Id, ParentSeq: parent.Seq, Seq: 99, Layer: LayerLineup, SlotRole: model.FpSlotRoleReference,
			ProbeId: lineupProbeReference, DueAt: now, SentAt: now, CreatedAt: now}
		require.NoError(t, model.InsertSentFpRunRequestChild(model.DB, child))
		done, err := model.CompleteFpRunRequest(model.DB, child.Id, 1, map[string]any{"status": model.FpRunRequestStatusPlanned, "due_at": now})
		require.NoError(t, err)
		require.True(t, done)

		rt.runToEnd(t, model.FpRunKindE2E, created.Id)
		run := rt.run(t, created.Id)
		assert.Equal(t, [2]any{model.FpRunStatusSucceeded, judge.ResultPass}, [2]any{run.Status, run.Result})
		var abandoned model.FpRunRequest
		require.NoError(t, model.DB.First(&abandoned, child.Id).Error)
		assert.Equal(t, [4]any{model.FpRunRequestStatusFailed, string(failureInterrupted), 1, 0.0},
			[4]any{abandoned.Status, abandoned.FailureClass, abandoned.Attempts, abandoned.CostUsd}, "failed without a further charge")
		requireSettled(t, run)
	})

	t.Run("drift L1 recount", func(t *testing.T) {
		// A drift run recounts L1 on the reference's free counting endpoint
		// when the baseline was counted there (dr §13.1): no generation, no
		// charge, one probe each.
		rt := newAuditRunTest(t)
		now := rt.log.now.Load()
		run := &model.FpRun{Kind: model.FpRunKindDrift, Status: model.FpRunStatusRunning, ModelKey: "model-a", MethodVersion: rt.version,
			BaselineId: rt.baseline.Id, Seed: "1f", NetworkPolicy: model.FpNetworkPolicyPublic, StartedAt: now, WindowEnd: now,
			HeartbeatAt: now, CreatedAt: now, LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.DB.Create(run).Error)
		var planned []model.FpRunRequest
		for i, str := range probe.L1Strings {
			planned = append(planned, model.FpRunRequest{RunId: run.Id, Seq: i + 1, Layer: LayerL1, SlotRole: model.FpSlotRoleReference, ProbeId: str.ID,
				Round: 1, SampleIdx: i, Status: model.FpRunRequestStatusPlanned, DueAt: now, CreatedAt: now})
		}
		require.NoError(t, model.DB.Create(&planned).Error)

		s := rt.tick(t, model.FpRunKindDrift)
		assert.Equal(t, [2]int{len(probe.L1Strings), len(probe.L1Strings)}, [2]int{s.SlotsSent, s.SlotsAnswered})
		assert.Equal(t, [2]int64{int64(len(probe.L1Strings)), 0}, [2]int64{rt.ref.counts.Load(), rt.ref.calls.Load()}, "counted, never generated")
		got := rt.run(t, run.Id)
		assert.Equal(t, [3]any{len(probe.L1Strings), int64(0), 0.0}, [3]any{got.ProbesSent, got.RefTokensUsed, got.RefCostUsd})
		rows, err := model.ListFpRunRequests(run.Id)
		require.NoError(t, err)
		for _, r := range rows {
			assert.Equal(t, [4]any{model.FpRunRequestStatusAnswered, model.FpUsageNone, 0.0, ""}, [4]any{r.Status, r.UsageState, r.CostUsd, r.FailureClass}, "row %d", r.Seq)
		}
		results, err := model.ListFpProbeResults(run.Id, LayerL1, sourceDrift)
		require.NoError(t, err)
		require.Len(t, results, len(probe.L1Strings))
		for _, res := range results {
			assert.Equal(t, [2]any{true, 100}, [2]any{res.Valid, res.InputTokens}, res.ProbeId)
		}
	})

	t.Run("concurrent ticks", func(t *testing.T) {
		rt := newAuditRunTest(t)
		now := rt.log.now.Load()
		created := rt.newRun(t, model.FpRunKindE2E, now)
		out, err := StartAuditRun(rt.ctx, created.Id, now)
		require.NoError(t, err)
		require.True(t, out.Started)
		finalized := 0
		for range 40 {
			summaries := make([]TickSummary, 2)
			var wg sync.WaitGroup
			for i := range summaries {
				wg.Go(func() {
					s, err := RunAuditTick(rt.ctx, model.FpRunKindE2E, nil)
					assert.NoError(t, err)
					summaries[i] = s
				})
			}
			wg.Wait()
			finalized += summaries[0].RunsFinalized + summaries[1].RunsFinalized
			rt.log.now.Add(60)
			if rt.run(t, created.Id).Status != model.FpRunStatusRunning {
				break
			}
		}
		run := rt.run(t, created.Id)
		assert.Equal(t, [2]any{model.FpRunStatusSucceeded, judge.ResultPass}, [2]any{run.Status, run.Result})
		assert.Equal(t, 1, finalized, "finalized once")
		rows := requireSettled(t, run)
		audited := int64(0)
		for _, r := range rows {
			if r.SlotRole != model.FpSlotRoleReference {
				audited += int64(r.Attempts)
			}
		}
		assert.Equal(t, rt.site.calls.Load(), audited, "no slot was sent twice")
		assert.Equal(t, int64(run.ProbesSent), audited)
		assert.Len(t, auditEntries(t, run.Id), 1)
	})
}

// ---------------------------------------------------------------------------
// Post-audit pipeline and model state (dr §9-§11)
// ---------------------------------------------------------------------------

// finishedRun is a run insertFinishedRun inserts as finished.
type finishedRun struct {
	kind, result string
	p            float64
	layers       int
	batches      []string
	flags        string
	// modelKey is the fixture's model when empty.
	modelKey string
}

// insertFinishedRun inserts r as a run that succeeded now, after the clock
// advanced a minute: settled, unlogged and not monitored.
func insertFinishedRun(t *testing.T, f *auditStartFixture, r finishedRun) *model.FpRun {
	t.Helper()
	now := f.log.now.Add(60)
	batches := r.batches
	if batches == nil {
		batches = []string{}
	}
	run := &model.FpRun{Kind: r.kind, Path: model.FpPathE2E, ModelKey: r.modelKey, MethodVersion: f.version, BaselineId: f.baseline.Id,
		Status: model.FpRunStatusSucceeded, Result: r.result, PAudit: r.p, ValidLayers: r.layers, BatchIds: model.LongText(testJSON(t, batches)),
		PurityFlags: r.flags, NetworkPolicy: model.FpNetworkPolicyPublic, ScheduledAt: now - 600, StartedAt: now - 600, FinishedAt: now,
		SettledAt: now, LogIndex: model.FpLogIndexNone}
	if run.ModelKey == "" {
		run.ModelKey, run.AuditTargetId = f.target.ModelKey, f.target.Id
	}
	require.NoError(t, model.CreateFpRun(run))
	return run
}

// finishFpRun inserts r finished and runs the post-audit pipeline on it.
func finishFpRun(t *testing.T, f *auditStartFixture, r finishedRun) *model.FpRun {
	t.Helper()
	run := insertFinishedRun(t, f, r)
	require.NoError(t, runAfterAudit(context.Background(), run.Id))
	return getFpRun(t, run.Id)
}

// finishPendingFpRun finishes the pending run id as r says (its kind and
// model stay), a minute later, and runs the post-audit pipeline on it.
func finishPendingFpRun(t *testing.T, f *auditStartFixture, id int64, r finishedRun) *model.FpRun {
	t.Helper()
	setPendingFpRunFinished(t, f, id, r)
	require.NoError(t, runAfterAudit(context.Background(), id))
	return getFpRun(t, id)
}

// setPendingFpRunFinished finishes the pending run id as r says, a minute
// later, without the post-audit pipeline.
func setPendingFpRunFinished(t *testing.T, f *auditStartFixture, id int64, r finishedRun) {
	t.Helper()
	now := f.log.now.Add(60)
	batches := r.batches
	if batches == nil {
		batches = []string{}
	}
	require.NoError(t, model.UpdateFpRun(id, map[string]any{"status": model.FpRunStatusSucceeded, "result": r.result, "p_audit": r.p,
		"valid_layers": r.layers, "batch_ids": testJSON(t, batches), "network_policy": model.FpNetworkPolicyPublic,
		"method_version": f.version, "baseline_id": f.baseline.Id, "started_at": now - 600, "finished_at": now, "settled_at": now}))
}

// statusNote is the JSON of one key of a status row's notes, "" when the
// key is missing.
func statusNote(t *testing.T, st *model.FpModelStatus, key string) string {
	t.Helper()
	var notes map[string]common.RawMessage
	require.NoError(t, common.UnmarshalJsonStr(st.Notes, &notes))
	return string(notes[key])
}

// getFpRun reads a run.
func getFpRun(t *testing.T, id int64) *model.FpRun {
	t.Helper()
	run, err := model.GetFpRun(id)
	require.NoError(t, err)
	return run
}

// modelStatusOf reads the e2e status row of a model.
func modelStatusOf(t *testing.T, modelKey string) *model.FpModelStatus {
	t.Helper()
	st, err := model.GetFpModelStatus(modelKey, model.FpPathE2E)
	require.NoError(t, err)
	require.NotNil(t, st)
	return st
}

// pendingConfirms are the pending confirm runs of a model, oldest first.
func pendingConfirms(t *testing.T, modelKey string) []model.FpRun {
	t.Helper()
	var runs []model.FpRun
	require.NoError(t, model.DB.Where("model_key = ? AND kind = ? AND status = ?", modelKey, model.FpRunKindConfirm,
		model.FpRunStatusPending).Order("id").Find(&runs).Error)
	return runs
}

// stateChangeEntries are the state_change entries of a model and their
// indexes, in log order.
func stateChangeEntries(t *testing.T, modelKey string) ([]StateChangeBody, []int64) {
	t.Helper()
	var bodies []StateChangeBody
	var indexes []int64
	for _, e := range requireLogConsistent(t) {
		if e.Type != string(LogEntryStateChange) {
			continue
		}
		if body := logEntryBody[StateChangeBody](t, e); body.Model == modelKey {
			bodies, indexes = append(bodies, body), append(indexes, e.LogIndex)
		}
	}
	return bodies, indexes
}

// incidentEntries are the entries of an incident and their indexes, in log
// order.
func incidentEntries(t *testing.T, incidentID int64) ([]IncidentBody, []int64) {
	t.Helper()
	var bodies []IncidentBody
	var indexes []int64
	for _, e := range requireLogConsistent(t) {
		if e.Type != string(LogEntryIncident) {
			continue
		}
		if body := logEntryBody[IncidentBody](t, e); body.IncidentID == incidentID {
			bodies, indexes = append(bodies, body), append(indexes, e.LogIndex)
		}
	}
	return bodies, indexes
}

// noticeDetail is the detail of the last root notice of kind about
// subject, "" when none was sent.
func noticeDetail(t *testing.T, kind, subject string) string {
	t.Helper()
	var rows []model.FpAdminNotice
	require.NoError(t, model.DB.Where("kind = ? AND subject = ?", kind, subject).Find(&rows).Error)
	if len(rows) == 0 {
		return ""
	}
	return rows[0].LastDetail
}

// diagnosisRecorder records the channel diagnoses the pipeline queues, as
// model/trigger/run.
type diagnosisRecorder struct {
	mu    sync.Mutex
	calls []string
}

func recordChannelDiagnoses(t *testing.T) *diagnosisRecorder {
	t.Helper()
	r := &diagnosisRecorder{}
	previous := enqueueChannelDiagnosis
	enqueueChannelDiagnosis = func(modelKey, trigger string, runID int64) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.calls = append(r.calls, fmt.Sprintf("%s/%s/%d", modelKey, trigger, runID))
		return nil
	}
	t.Cleanup(func() { enqueueChannelDiagnosis = previous })
	return r
}

// take returns the calls recorded since the last take.
func (r *diagnosisRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := r.calls
	r.calls = nil
	return calls
}

// TestModelStatePipeline checks the post-audit pipeline (dr §9, §21 item 7)
// on the configured database: an e2e REJECT through the tick engine opens
// a review, queues a confirm that the e-value alarm and the L1 flag join,
// and queues channel diagnoses; the confirm's REJECT on other batches opens
// the incident with the pooled mix and attribution and its entries; three
// PASS audits and the resolution clear it, after a refused admin note left
// nothing behind. Synthetic runs check the passive flag entries, the
// confirm retries and their cap, the closing confirm, the provisional and
// final BH dismissal, the e-value alarm and its reset, a run without a
// valid layer, the baseline choice and the notes, and the maintenance
// replay and sweeps.
func TestModelStatePipeline(t *testing.T) {
	ctx := context.Background()

	t.Run("reject, confirm, incident and recovery", func(t *testing.T) {
		rt := newAuditRunTest(t)
		rt.site.substitute = true
		diagnoses := recordChannelDiagnoses(t)
		baseline, err := model.GetFpBaseline(rt.baseline.Id)
		require.NoError(t, err)
		require.GreaterOrEqual(t, baseline.LogIndex, int64(0), "the log opened with the baseline")

		created := rt.newRun(t, model.FpRunKindE2E, rt.log.now.Load())
		assert.Zero(t, rt.runToEnd(t, model.FpRunKindE2E, created.Id).Errors)
		run := rt.run(t, created.Id)
		require.Equal(t, judge.ResultReject, run.Result)
		at := run.MonitoredAt
		require.Positive(t, at, "step A ran")
		assert.Equal(t, model.FpBHStateProvisionalDiscovery, run.BhState, "the only p-value of its day")
		def, err := activeAuditMethod(model.DB)
		require.NoError(t, err)
		// The plan, and so p_audit, depends on the secret draw: the e-value
		// alarm is computed from it.
		e, alarmed := judge.UpdateEValue(0, run.PAudit, def.Thresholds)
		assert.InDelta(t, e, run.EValue, 1e-9)

		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [4]any{judge.StatePendingReview, model.FpModelStatusReasonReviewPending, run.FinishedAt, at},
			[4]any{st.State, st.Reason, st.ReviewSince, st.Since})
		assert.Equal(t, [4]any{1, 0, run.FinishedAt, run.EValue}, [4]any{st.Runs7d, st.Pass7d, st.LastRunAt, st.EValue})
		lo, hi := stats.Wilson(0, 1, stateWilsonConf)
		assert.Equal(t, [2]float64{lo, hi}, [2]float64{st.WilsonLo, st.WilsonHi})
		assert.Equal(t, [3]any{rt.baseline.Id, SourceTypeOfficial, rt.version}, [3]any{st.BaselineId, st.BaselineSource, st.MethodVersion})
		assert.JSONEq(t, `[]`, statusNote(t, st, "indistinguishable_from"), "the calibration tells model-b apart")
		skipped := rt.record(t, run).Skipped
		if skipped == nil {
			skipped = map[string]string{}
		}
		assert.JSONEq(t, testJSON(t, skipped), statusNote(t, st, "skipped_layers"), "the layers the audit could not use")
		changes, indexes := stateChangeEntries(t, "model-a")
		require.Len(t, changes, 1)
		assert.Equal(t, StateChangeBody{Model: "model-a", Path: model.FpPathE2E, From: "", To: judge.StatePendingReview,
			Reason: model.FpModelStatusReasonReviewPending, PurityFlags: []string{FlagL1Mismatch, FlagMixedRouting}, At: at,
			AuditLogIndexes: []int64{run.LogIndex}, BaselineLogIndex: baseline.LogIndex}, changes[0])
		assert.Equal(t, indexes[0], st.StateLogIndex)

		// Step C: one confirm for the REJECT, which the L1 flag joined (and
		// first the e-value alarm when the REJECT raised it), and the channel
		// diagnoses of the pending review and of the REJECT.
		ref := confirmTriggerRefPrefix + strconv.FormatInt(run.Id, 10)
		confirms := pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1)
		confirm := confirms[0]
		assert.Equal(t, [5]any{model.FpTriggerReject, ref, run.Id, rt.target.Id, model.FpLogIndexNone},
			[5]any{confirm.TriggerKind, confirm.TriggerRef, confirm.ConfirmOf, confirm.AuditTargetId, confirm.LogIndex})
		assert.True(t, confirm.ScheduledAt >= at+5*60 && confirm.ScheduledAt <= at+55*60, "scheduled %d s after", confirm.ScheduledAt-at)
		joined, alarmRun := []ConfirmJoin{{Trigger: model.FpTriggerL1Flag, Ref: ref, At: at}}, int64(0)
		if alarmed {
			joined, alarmRun = append([]ConfirmJoin{{Trigger: model.FpTriggerEAlarm, Ref: ref, At: at}}, joined...), confirm.Id
		}
		assert.Equal(t, joined, decodeAuditProgress(&confirm).Joined)
		assert.Equal(t, [3]int64{1, alarmRun, at}, [3]int64{int64(st.ConfirmAttempts), st.EAlarmRunId, st.L1FlagAt})
		assert.Equal(t, []string{fmt.Sprintf("model-a/pending/%d", run.Id), fmt.Sprintf("model-a/reject/%d", run.Id)}, diagnoses.take())
		assert.JSONEq(t, fmt.Sprintf(`{"Model":"model-a","Run":%d,"Outcome":"l1_mismatch"}`, run.Id),
			noticeDetail(t, NoticeL1Flag, "model:model-a"))
		assert.Empty(t, noticeDetail(t, NoticeL0Flag, "model:model-a"))

		// The confirm runs at its time on other batches and REJECTs: the
		// review is confirmed and the incident opens. As the alarm's confirm
		// it restarts the monitor; otherwise its p-value may raise the alarm,
		// whose confirm is queued.
		rt.log.now.Store(confirm.ScheduledAt)
		assert.Zero(t, rt.runToEnd(t, model.FpRunKindConfirm, confirm.Id).Errors)
		done := rt.run(t, confirm.Id)
		require.Equal(t, [2]string{model.FpRunStatusSucceeded, judge.ResultReject}, [2]string{done.Status, done.Result})
		reviewBatches, err := runBatchIDs(run)
		require.NoError(t, err)
		confirmBatches, err := runBatchIDs(done)
		require.NoError(t, err)
		require.NotEmpty(t, confirmBatches)
		for _, id := range confirmBatches {
			assert.NotContains(t, reviewBatches, id, "the confirm left out the review's batches")
		}
		assert.Equal(t, joined, decodeAuditProgress(done).Joined, "the joined triggers stay with the run")
		confirmedAt := done.MonitoredAt
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [2]string{judge.StateInconsistent, model.FpModelStatusReasonConfirmedReject}, [2]string{st.State, st.Reason})
		e, raised := judge.UpdateEValue(e, done.PAudit, def.Thresholds)
		assert.InDelta(t, e, done.EValue, 1e-9)
		alarmConfirms := 0
		if alarmed {
			assert.Equal(t, [2]any{0.0, int64(0)}, [2]any{st.EValue, st.EAlarmRunId}, "the alarm's confirm ended REJECT")
		} else {
			assert.InDelta(t, e, st.EValue, 1e-9)
			if raised {
				alarmConfirms = 1
			}
		}
		confirms = pendingConfirms(t, "model-a")
		require.Len(t, confirms, alarmConfirms, "a confirm's REJECT queues no confirm of its own")
		for _, c := range confirms {
			assert.Equal(t, [4]any{model.FpTriggerEAlarm, confirmTriggerRefPrefix + strconv.FormatInt(done.Id, 10), int64(0), c.Id},
				[4]any{c.TriggerKind, c.TriggerRef, c.ConfirmOf, st.EAlarmRunId}, "no review is open")
		}
		assert.Equal(t, [2]any{0, int64(0)}, [2]any{st.ConfirmAttempts, st.ReviewSince}, "the review closed")

		inc, err := model.GetLatestFpIncident("model-a")
		require.NoError(t, err)
		require.NotNil(t, inc)
		assert.JSONEq(t, fmt.Sprintf("[%d,%d]", run.Id, done.Id), inc.TriggerRunIds)
		assert.Equal(t, [3]int64{confirmedAt, 0, 0}, [3]int64{inc.OpenedAt, inc.ResolvedAt, inc.RecoveredAt})
		events, eventIndexes := incidentEntries(t, inc.Id)
		require.Len(t, events, 1)
		assert.Equal(t, IncidentBody{IncidentID: inc.Id, Model: "model-a", Event: IncidentEventOpened, At: confirmedAt,
			TriggerLogIndexes: []int64{run.LogIndex, done.LogIndex}}, events[0])
		assert.JSONEq(t, testJSON(t, eventIndexes), inc.LogIndexes)
		changes, indexes = stateChangeEntries(t, "model-a")
		require.Len(t, changes, 2)
		assert.Equal(t, StateChangeBody{Model: "model-a", Path: model.FpPathE2E, From: judge.StatePendingReview, To: judge.StateInconsistent,
			Reason: model.FpModelStatusReasonConfirmedReject, PurityFlags: []string{FlagL1Mismatch, FlagMixedRouting}, At: confirmedAt,
			AuditLogIndexes: []int64{done.LogIndex}, BaselineLogIndex: baseline.LogIndex, IncidentID: inc.Id}, changes[1])
		assert.Equal(t, [2]int64{indexes[1], indexes[1] - 1}, [2]int64{st.StateLogIndex, eventIndexes[0]},
			"the incident entry, then the state change")
		var attribution struct {
			Top       string             `json:"top"`
			Posterior map[string]float64 `json:"posterior"`
		}
		require.NoError(t, common.UnmarshalJsonStr(st.Attribution, &attribution))
		assert.Equal(t, "model-b", attribution.Top, "pooled over both runs")
		assert.Greater(t, attribution.Posterior["model-b"], 0.95)
		var mix MixPublic
		require.NoError(t, common.UnmarshalJsonStr(st.MixEstimate, &mix))
		require.NotNil(t, mix.Eps)
		assert.Equal(t, [2]any{mixG1Attributed, 1.0}, [2]any{mix.G1Source, *mix.Eps})
		assert.JSONEq(t, fmt.Sprintf(`{"Id":%d,"Model":"model-a","Path":"e2e"}`, inc.Id),
			noticeDetail(t, NoticeIncidentOpened, "incident:"+strconv.FormatInt(inc.Id, 10)))
		assert.Equal(t, []string{fmt.Sprintf("model-a/inconsistent/%d", done.Id)}, diagnoses.take())

		// Three PASS audits keep the model inconsistent while the incident
		// is open.
		for i, reason := range []string{model.FpModelStatusReasonAwaitingClearPasses, model.FpModelStatusReasonAwaitingClearPasses,
			model.FpModelStatusReasonIncidentOpen} {
			finishFpRun(t, rt.auditStartFixture, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.5, layers: 2})
			st = modelStatusOf(t, "model-a")
			assert.Equal(t, [2]string{judge.StateInconsistent, reason}, [2]string{st.State, st.Reason}, "PASS %d", i+1)
		}
		changes, _ = stateChangeEntries(t, "model-a")
		require.Len(t, changes, 4)
		assert.Equal(t, [3]any{model.FpModelStatusReasonAwaitingClearPasses, model.FpModelStatusReasonIncidentOpen, inc.Id},
			[3]any{changes[2].Reason, changes[3].Reason, changes[3].IncidentID})

		// A refused admin action appends nothing and changes nothing.
		now := rt.log.now.Load()
		entries := len(requireLogConsistent(t))
		for _, c := range []struct {
			name   string
			id     int64
			action string
			note   string
		}{
			{"a note naming an address", inc.Id, IncidentActionRouteChanged, "moved to https://upstream.example"},
			{"a blank note", inc.Id, IncidentActionOther, " "},
			{"an action of the channel diagnosis", inc.Id, IncidentActionChannelDiagnosis, "checked"},
			{"an unknown incident", inc.Id + 100, IncidentActionOther, "checked"},
		} {
			assert.Error(t, AddIncidentAction(ctx, c.id, c.action, c.note, now), c.name)
		}
		assert.Len(t, requireLogConsistent(t), entries, "a refused action appends nothing")
		stored, err := model.GetFpIncident(inc.Id)
		require.NoError(t, err)
		assert.Equal(t, inc.Actions, stored.Actions)
		require.NoError(t, AddIncidentAction(ctx, inc.Id, IncidentActionRouteChanged, "The route was changed.", now))
		events, _ = incidentEntries(t, inc.Id)
		require.Len(t, events, 2)
		assert.Equal(t, IncidentBody{IncidentID: inc.Id, Model: "model-a", Event: IncidentEventAction, At: now,
			Action: IncidentActionRouteChanged, Note: "The route was changed."}, events[1])

		// The resolution clears the model, which marks the incident
		// recovered.
		now = rt.log.now.Add(60)
		require.NoError(t, ResolveIncident(ctx, inc.Id, "", now))
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [2]string{judge.StateConsistent, model.FpModelStatusReasonPassesInWindow}, [2]string{st.State, st.Reason})
		stored, err = model.GetFpIncident(inc.Id)
		require.NoError(t, err)
		assert.Equal(t, [2]int64{now, now}, [2]int64{stored.ResolvedAt, stored.RecoveredAt})
		events, eventIndexes = incidentEntries(t, inc.Id)
		var kinds []string
		for _, e := range events {
			kinds = append(kinds, e.Event)
		}
		assert.Equal(t, []string{IncidentEventOpened, IncidentEventAction, IncidentEventResolved, IncidentEventRecovered}, kinds)
		assert.JSONEq(t, testJSON(t, eventIndexes), stored.LogIndexes)
		var actions []map[string]any
		require.NoError(t, common.UnmarshalJsonStr(string(stored.Actions), &actions))
		kinds = nil
		for _, a := range actions {
			kinds = append(kinds, a["kind"].(string))
		}
		assert.Equal(t, []string{IncidentEventOpened, IncidentEventAction, IncidentEventResolved, IncidentEventRecovered}, kinds)
		changes, _ = stateChangeEntries(t, "model-a")
		require.Len(t, changes, 5)
		assert.Equal(t, [4]any{judge.StateInconsistent, judge.StateConsistent, model.FpModelStatusReasonPassesInWindow, int64(0)},
			[4]any{changes[4].From, changes[4].To, changes[4].Reason, changes[4].IncidentID})
		assert.Error(t, ResolveIncident(ctx, inc.Id, "", now), "already resolved")
		assert.Empty(t, diagnoses.take())
	})

	t.Run("passive flags", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		for range 3 {
			finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.5, layers: 2})
		}
		st := modelStatusOf(t, "model-a")
		require.Equal(t, judge.StateConsistent, st.State)
		since := st.Since
		changes, _ := stateChangeEntries(t, "model-a")
		count := len(changes)
		refresh := func(at int64) []StateChangeBody {
			t.Helper()
			require.NoError(t, RefreshModelState(ctx, "model-a", at))
			changes, _ := stateChangeEntries(t, "model-a")
			added := changes[count:]
			count = len(changes)
			return added
		}
		now := f.log.now.Add(60)
		alarm := func(detector, flag string, expiresAt int64) {
			t.Helper()
			require.NoError(t, model.DB.Create(&model.FpPassiveAlarm{ModelKey: "model-a", Detector: detector, Flag: flag, ExpiresAt: expiresAt,
				CreatedAt: now, LastSeenAt: now}).Error)
		}
		flagChange := func(at int64, names ...string) StateChangeBody {
			if names == nil {
				names = []string{}
			}
			return StateChangeBody{Model: "model-a", Path: model.FpPathE2E, From: judge.StateConsistent, To: judge.StateConsistent,
				Reason: stateReasonPurityFlags, PurityFlags: names, At: at, AuditLogIndexes: []int64{}, BaselineLogIndex: changes[0].BaselineLogIndex}
		}

		alarm("usage", FlagUsageInconsistent, now+3600)
		assert.Equal(t, []StateChangeBody{flagChange(now, FlagUsageInconsistent)}, refresh(now), "a passive flag appeared")
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, since, st.Since, "the state did not change")
		var flags []RunPurityFlag
		require.NoError(t, common.UnmarshalJsonStr(st.PurityFlags, &flags))
		assert.Equal(t, []RunPurityFlag{{Name: FlagUsageInconsistent, Source: purityFlagSourcePassive, Since: now}}, flags)
		// The same name set appends nothing, also with a second alarm of the
		// flag.
		assert.Empty(t, refresh(now+60))
		alarm("usage-2", FlagUsageInconsistent, now+7200)
		assert.Empty(t, refresh(now+120))
		alarm("cache", FlagCacheSuspected, now+600)
		assert.Equal(t, []StateChangeBody{flagChange(now+180, FlagCacheSuspected, FlagUsageInconsistent)}, refresh(now+180), "sorted names")
		assert.Equal(t, []StateChangeBody{flagChange(now+601, FlagUsageInconsistent)}, refresh(now+601), "a passive flag expired")
		assert.Empty(t, refresh(now+3601), "the second alarm keeps the flag")
		assert.Equal(t, []StateChangeBody{flagChange(now + 7201)}, refresh(now+7201))
		assert.Equal(t, since, modelStatusOf(t, "model-a").Since)
	})

	t.Run("confirms of a review", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		diagnoses := recordChannelDiagnoses(t)
		reject := finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultReject, p: 0.001, layers: 2,
			batches: []string{f.kbf[0], f.fc[0]}})
		assert.Equal(t, model.FpBHStateProvisionalDiscovery, reject.BhState)
		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [3]any{judge.StatePendingReview, model.FpModelStatusReasonReviewPending, 1}, [3]any{st.State, st.Reason, st.ConfirmAttempts})
		assert.Equal(t, []string{fmt.Sprintf("model-a/pending/%d", reject.Id), fmt.Sprintf("model-a/reject/%d", reject.Id)}, diagnoses.take())
		confirms := pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1)
		assert.Equal(t, [2]any{model.FpTriggerReject, reject.Id}, [2]any{confirms[0].TriggerKind, confirms[0].ConfirmOf})

		// Inconclusive confirms are retried while the review stays open, up
		// to the review's cap of three confirms; then root is told.
		for attempt := 1; attempt <= 3; attempt++ {
			done := finishPendingFpRun(t, f, confirms[0].Id, finishedRun{result: judge.ResultInconclusive, batches: []string{f.kbf[1], f.fc[1]}})
			assert.Equal(t, model.FpBHStateNone, done.BhState)
			st = modelStatusOf(t, "model-a")
			assert.Equal(t, [2]string{judge.StatePendingReview, model.FpModelStatusReasonReviewPending}, [2]string{st.State, st.Reason})
			next := pendingConfirms(t, "model-a")
			if attempt < 3 {
				require.Len(t, next, 1, "attempt %d", attempt)
				assert.Equal(t, [4]any{model.FpTriggerConfirmRetry, confirmTriggerRefPrefix + strconv.FormatInt(done.Id, 10), reject.Id, attempt + 1},
					[4]any{next[0].TriggerKind, next[0].TriggerRef, next[0].ConfirmOf, st.ConfirmAttempts}, "attempt %d", attempt)
				assert.Empty(t, noticeDetail(t, NoticeConfirmUnresolved, "model:model-a"))
				confirms = next
				continue
			}
			assert.Empty(t, next, "the review's confirms are used up")
			assert.Equal(t, 3, st.ConfirmAttempts)
			assert.JSONEq(t, fmt.Sprintf(`{"Model":"model-a","Run":%d,"Attempts":3}`, done.Id),
				noticeDetail(t, NoticeConfirmUnresolved, "model:model-a"))
		}

		// A confirm PASS on a batch of the review leaves it open; one on
		// other batches closes it.
		id, created, err := EnqueueConfirmAudit(ConfirmRequest{ModelKey: "model-a", Trigger: model.FpTriggerManual})
		require.NoError(t, err)
		require.True(t, created)
		assert.Equal(t, reject.Id, getFpRun(t, id).ConfirmOf)
		finishPendingFpRun(t, f, id, finishedRun{result: judge.ResultPass, p: 0.6, layers: 2, batches: []string{f.kbf[0], f.fc[2]}})
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [3]any{judge.StatePendingReview, reject.FinishedAt, 3}, [3]any{st.State, st.ReviewSince, st.ConfirmAttempts})
		id, created, err = EnqueueConfirmAudit(ConfirmRequest{ModelKey: "model-a", Trigger: model.FpTriggerManual})
		require.NoError(t, err)
		require.True(t, created)
		closing := finishPendingFpRun(t, f, id, finishedRun{result: judge.ResultPass, p: 0.6, layers: 2, batches: []string{f.kbf[2], f.fc[2]}})
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [4]any{judge.StateInsufficient, model.FpModelStatusReasonTooFewPasses, int64(0), 0},
			[4]any{st.State, st.Reason, st.ReviewSince, st.ConfirmAttempts}, "the review closed")
		changes, _ := stateChangeEntries(t, "model-a")
		last := changes[len(changes)-1]
		assert.Equal(t, [4]any{judge.StatePendingReview, judge.StateInsufficient, closing.MonitoredAt, []int64{}},
			[4]any{last.From, last.To, last.At, last.AuditLogIndexes}, "unlogged runs are not cited")
		assert.Empty(t, diagnoses.take())
		assert.Empty(t, pendingConfirms(t, "model-a"))
	})

	// zRuns inserts five PASS runs of another model, p 0.9, that finish
	// after the clock advanced; they count in the day's BH pass.
	zRuns := func(t *testing.T, f *auditStartFixture) {
		t.Helper()
		for range 5 {
			insertFinishedRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.9, layers: 2, modelKey: "model-z"})
		}
	}

	t.Run("provisional BH dismissal", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		diagnoses := recordChannelDiagnoses(t)
		zRuns(t, f)
		reject := finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultReject, p: 0.009, layers: 2,
			batches: []string{f.kbf[0]}})
		assert.Equal(t, model.FpBHStateProvisionalDismissed, reject.BhState, "0.009 is no discovery among six p-values")
		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [3]any{judge.StateInsufficient, model.FpModelStatusReasonReviewUnconfirmed, reject.FinishedAt},
			[3]any{st.State, st.Reason, st.ReviewSince})
		confirms := pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1, "every REJECT queues a confirm")
		assert.Equal(t, model.FpTriggerReject, confirms[0].TriggerKind)
		assert.Equal(t, []string{fmt.Sprintf("model-a/reject/%d", reject.Id)}, diagnoses.take(), "no pending review")
	})

	t.Run("final BH dismissal", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		reject := finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultReject, p: 0.009, layers: 2,
			batches: []string{f.kbf[0]}})
		assert.Equal(t, model.FpBHStateProvisionalDiscovery, reject.BhState)
		require.Equal(t, judge.StatePendingReview, modelStatusOf(t, "model-a").State)
		zRuns(t, f)
		dayEnd := BudgetDayStart(reject.FinishedAt) + 86400

		// Until 00:15 UTC the day's final pass waits.
		summary, err := RunMaintenance(ctx, dayEnd+10*60)
		require.NoError(t, err)
		assert.Equal(t, [2]int{0, 0}, [2]int{summary.BHDays, summary.BHRuns})
		assert.Equal(t, judge.StatePendingReview, modelStatusOf(t, "model-a").State)
		assert.Equal(t, 1, summary.RunsMissed, "the confirm's window passed")

		final := dayEnd + bhFinalDelaySeconds + 60
		summary, err = RunMaintenance(ctx, final)
		require.NoError(t, err)
		assert.Equal(t, [2]int{1, 6}, [2]int{summary.BHDays, summary.BHRuns})
		assert.Equal(t, model.FpBHStateDismissed, getFpRun(t, reject.Id).BhState)
		var dismissed int64
		require.NoError(t, model.DB.Model(&model.FpRun{}).Where("bh_state = ?", model.FpBHStateDismissed).Count(&dismissed).Error)
		assert.Equal(t, int64(6), dismissed)
		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [2]string{judge.StateInsufficient, model.FpModelStatusReasonReviewUnconfirmed}, [2]string{st.State, st.Reason})
		changes, _ := stateChangeEntries(t, "model-a")
		last := changes[len(changes)-1]
		assert.Equal(t, [4]any{judge.StatePendingReview, judge.StateInsufficient, model.FpModelStatusReasonReviewUnconfirmed, final},
			[4]any{last.From, last.To, last.Reason, last.At})

		summary, err = RunMaintenance(ctx, final+3600)
		require.NoError(t, err)
		assert.Zero(t, summary.BHDays, "the day is final")
	})

	t.Run("e-value monitor", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		def, err := activeAuditMethod(model.DB)
		require.NoError(t, err)

		// A run without a valid layer is neither monitored nor in the BH
		// pass.
		none := finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultInconclusive})
		assert.Equal(t, [3]any{model.FpBHStateNone, 0.0, true}, [3]any{none.BhState, none.EValue, none.MonitoredAt > 0})
		assert.Zero(t, modelStatusOf(t, "model-a").EValue)

		e := 0.0
		pass := func() *model.FpRun {
			t.Helper()
			run := finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.02, layers: 2})
			e, _ = judge.UpdateEValue(e, 0.02, def.Thresholds)
			assert.InDelta(t, e, run.EValue, 1e-9)
			assert.InDelta(t, e, modelStatusOf(t, "model-a").EValue, 1e-9)
			return run
		}
		for range 3 {
			pass()
		}
		assert.Empty(t, pendingConfirms(t, "model-a"))
		alarmed := pass()
		require.GreaterOrEqual(t, alarmed.EValue, 100.0)
		confirms := pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1)
		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [5]any{model.FpTriggerEAlarm, confirmTriggerRefPrefix + strconv.FormatInt(alarmed.Id, 10), int64(0), 0, confirms[0].Id},
			[5]any{confirms[0].TriggerKind, confirms[0].TriggerRef, confirms[0].ConfirmOf, st.ConfirmAttempts, st.EAlarmRunId})

		// While its confirm is pending the repeated alarm adds nothing.
		pass()
		again := pendingConfirms(t, "model-a")
		require.Len(t, again, 1)
		assert.Equal(t, confirms[0].Id, again[0].Id)
		assert.Empty(t, decodeAuditProgress(&again[0]).Joined)

		// An inconclusive alarm confirm keeps the e-value and frees the next
		// alarm.
		finishPendingFpRun(t, f, confirms[0].Id, finishedRun{result: judge.ResultInconclusive})
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [2]any{int64(0), e}, [2]any{st.EAlarmRunId, st.EValue})
		pass()
		confirms = pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1)
		assert.Equal(t, [2]any{model.FpTriggerEAlarm, confirms[0].Id}, [2]any{confirms[0].TriggerKind, modelStatusOf(t, "model-a").EAlarmRunId})

		// A conclusive alarm confirm resets the monitor.
		done := finishPendingFpRun(t, f, confirms[0].Id, finishedRun{result: judge.ResultPass, p: 0.5, layers: 2})
		e, _ = judge.UpdateEValue(e, 0.5, def.Thresholds)
		assert.InDelta(t, e, done.EValue, 1e-9, "the run keeps the value it raised")
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [2]any{0.0, int64(0)}, [2]any{st.EValue, st.EAlarmRunId})
		e = 0
		pass()
		assert.Empty(t, pendingConfirms(t, "model-a"))

		// An alarm confirm that finished but whose own monitor step has not
		// run yet still holds the alarm when another run of the model is
		// monitored first; its step A then resets the monitor.
		for range 2 {
			pass()
		}
		assert.Empty(t, pendingConfirms(t, "model-a"))
		pass()
		confirms = pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1)
		alarmConfirm := confirms[0].Id
		require.Equal(t, alarmConfirm, modelStatusOf(t, "model-a").EAlarmRunId)
		setPendingFpRunFinished(t, f, alarmConfirm, finishedRun{result: judge.ResultPass, p: 0.5, layers: 2})
		pass()
		assert.Empty(t, pendingConfirms(t, "model-a"), "the repeated alarm queues no second confirm")
		assert.Equal(t, alarmConfirm, modelStatusOf(t, "model-a").EAlarmRunId)
		require.NoError(t, runAfterAudit(ctx, alarmConfirm))
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [2]any{0.0, int64(0)}, [2]any{st.EValue, st.EAlarmRunId}, "the alarm's confirm reset the monitor")
	})

	t.Run("a failed state refresh loses no confirm", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		diagnoses := recordChannelDiagnoses(t)
		// A run of the model's window whose purity flags are unreadable
		// makes every state refresh fail after the monitor step committed.
		insertFinishedRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.5, layers: 2, flags: "{"})
		reject := insertFinishedRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultReject, p: 0.001, layers: 2,
			batches: []string{f.kbf[0]}})
		err := runAfterAudit(ctx, reject.Id)
		var stored *storedDataError
		require.ErrorAs(t, err, &stored)
		assert.Positive(t, getFpRun(t, reject.Id).MonitoredAt, "step A committed")
		confirms := pendingConfirms(t, "model-a")
		require.Len(t, confirms, 1, "the REJECT's confirm committed with step A")
		assert.Equal(t, [3]any{model.FpTriggerReject, confirmTriggerRefPrefix + strconv.FormatInt(reject.Id, 10), reject.Id},
			[3]any{confirms[0].TriggerKind, confirms[0].TriggerRef, confirms[0].ConfirmOf})
		assert.Equal(t, 1, modelStatusOf(t, "model-a").ConfirmAttempts)
		assert.Equal(t, []string{fmt.Sprintf("model-a/reject/%d", reject.Id)}, diagnoses.take(), "step C's diagnosis follows the failed refresh")

		// The run is monitored, so the maintenance replays nothing; a
		// repeated pipeline starts nothing twice.
		unmonitored, err := model.ListUnmonitoredFpRuns(0)
		require.NoError(t, err)
		assert.Len(t, unmonitored, 1, "only the run with unreadable flags is left")
		assert.ErrorAs(t, runAfterAudit(ctx, reject.Id), &stored)
		assert.Len(t, pendingConfirms(t, "model-a"), 1)
		assert.Empty(t, diagnoses.take())
	})

	t.Run("a state kept before genesis", func(t *testing.T) {
		f := newAuditStartFixture(t)
		now := f.log.now.Load()
		require.NoError(t, model.DB.Create(&model.FpPassiveAlarm{ModelKey: "model-a", Detector: "usage", Flag: FlagUsageInconsistent,
			ExpiresAt: now + 86400, CreatedAt: now, LastSeenAt: now}).Error)
		require.NoError(t, RefreshModelState(ctx, "model-a", now))
		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [3]any{judge.StateInsufficient, model.FpModelStatusReasonTooFewPasses, int64(-1)},
			[3]any{st.State, st.Reason, st.StateLogIndex}, "nothing is logged before genesis")
		since := st.Since

		// After genesis the first refresh logs the stored state and flags,
		// though neither changed; the next one appends nothing.
		f.openLog(t)
		baseline, err := model.GetFpBaseline(f.baseline.Id)
		require.NoError(t, err)
		require.NoError(t, RefreshModelState(ctx, "model-a", now+60))
		changes, indexes := stateChangeEntries(t, "model-a")
		require.Len(t, changes, 1)
		assert.Equal(t, StateChangeBody{Model: "model-a", Path: model.FpPathE2E, From: "", To: judge.StateInsufficient,
			Reason: model.FpModelStatusReasonTooFewPasses, PurityFlags: []string{FlagUsageInconsistent}, At: now + 60,
			AuditLogIndexes: []int64{}, BaselineLogIndex: baseline.LogIndex}, changes[0])
		st = modelStatusOf(t, "model-a")
		assert.Equal(t, [2]int64{indexes[0], since}, [2]int64{st.StateLogIndex, st.Since})
		require.NoError(t, RefreshModelState(ctx, "model-a", now+120))
		changes, _ = stateChangeEntries(t, "model-a")
		assert.Len(t, changes, 1)
	})

	t.Run("baseline choice and notes", func(t *testing.T) {
		f := newAuditStartFixture(t)
		f.openLog(t)
		for range 3 {
			finishFpRun(t, f, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.5, layers: 2})
		}
		now := f.log.now.Load()
		st := modelStatusOf(t, "model-a")
		require.Equal(t, judge.StateConsistent, st.State)
		assert.InDelta(t, float64(now-(logTestNow-500))/86400, st.BaselineAgeDays, 1e-9)
		// The notes: no indistinguishable model, no skipped layer (the runs
		// carry no record), three unused batches of five uses per bank at
		// two audits a day, and today's empty e2e pool under its cap.
		assert.JSONEq(t, fmt.Sprintf(`{"indistinguishable_from":[],"skipped_layers":{},
			"bank":{"kbf":{"eligible":3,"days":7},"fc":{"eligible":3,"days":7}},
			"budget":{"day":%q,"spent":{"tokens":0,"usd":0},"reserved":{"tokens":0,"usd":0},"cap":{"tokens":3000000,"usd":0}}}`,
			BudgetDayName(BudgetDayStart(now))), st.Notes)

		openRouterData := maps.Clone(f.data)
		openRouterData["source_type"] = SourceTypeOpenRouter
		openRouter := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOpenRouter, ReferenceId: 99, MethodVersion: f.version,
			CapturedAt: now, Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, openRouterData)), LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpBaseline(model.DB, openRouter))
		for _, c := range []struct {
			name          string
			official      map[string]any
			baseline      int64
			source        string
			state, reason string
		}{
			{"a fresh official baseline", nil, f.baseline.Id, SourceTypeOfficial, judge.StateConsistent, model.FpModelStatusReasonPassesInWindow},
			{"a stale official baseline wins over a fresh OpenRouter one", map[string]any{"status": model.FpBaselineStatusStale},
				f.baseline.Id, SourceTypeOfficial, judge.StateInsufficient, model.FpModelStatusReasonBaselineStale},
			{"an official baseline past the freshness limit", map[string]any{"status": model.FpBaselineStatusActive, "captured_at": now - 15*86400},
				f.baseline.Id, SourceTypeOfficial, judge.StateInsufficient, model.FpModelStatusReasonBaselineStale},
			{"without an official candidate", map[string]any{"status": model.FpBaselineStatusSuperseded, "captured_at": logTestNow - 500},
				openRouter.Id, SourceTypeOpenRouter, judge.StateConsistent, model.FpModelStatusReasonPassesInWindow},
		} {
			if c.official != nil {
				require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, c.official))
			}
			require.NoError(t, RefreshModelState(ctx, "model-a", now))
			st = modelStatusOf(t, "model-a")
			assert.Equal(t, [4]any{c.baseline, c.source, c.state, c.reason}, [4]any{st.BaselineId, st.BaselineSource, st.State, st.Reason}, c.name)
		}

		// indistinguishable_from: the discriminators of the model's family
		// that the calibration does not tell apart, or never measured.
		require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, map[string]any{"status": model.FpBaselineStatusActive}))
		data := maps.Clone(f.data)
		data["discriminators"] = []any{
			map[string]any{"reference_id": 70, "model_key": "model-c", "vendor": VendorOpenAI, "source_type": SourceTypeOfficial},
			map[string]any{"reference_id": 71, "model_key": "model-d", "vendor": VendorOpenAI, "source_type": SourceTypeOfficial},
			map[string]any{"reference_id": 72, "model_key": "model-e", "vendor": VendorGoogle, "source_type": SourceTypeOfficial},
		}
		f.setData(t, data)
		require.NoError(t, model.UpdateFpBaseline(f.baseline.Id, map[string]any{"calibration": `{"distinguish":{"model-c":0.99,"model-d":0.2}}`}))
		require.NoError(t, RefreshModelState(ctx, "model-a", now))
		assert.JSONEq(t, `["model-d"]`, statusNote(t, modelStatusOf(t, "model-a"), "indistinguishable_from"), "the baseline's vendor")
		require.NoError(t, model.UpdateFpAuditTarget(f.target.Id, map[string]any{"family": VendorGoogle}))
		require.NoError(t, RefreshModelState(ctx, "model-a", now))
		assert.JSONEq(t, `["model-e"]`, statusNote(t, modelStatusOf(t, "model-a"), "indistinguishable_from"), "the target's family")
	})

	t.Run("maintenance replay and sweep", func(t *testing.T) {
		rt := newAuditRunTest(t)
		now := rt.log.now.Load()
		// The schedule of the system tasks (dr §17): the e2e task runs for
		// an enabled target and ticks fast while a run is due, its answers
		// cached.
		resetAuditTaskCache()
		t.Cleanup(resetAuditTaskCache)
		e2eTask, maintenanceTask, referenceTask := model.SystemTaskTypeFingerprintE2E, model.SystemTaskTypeFingerprintMaintenance,
			model.SystemTaskTypeFingerprintReference
		assert.Equal(t, [6]any{true, 10 * time.Minute, true, time.Hour, true, time.Hour},
			[6]any{AuditTaskEnabled(e2eTask), AuditTaskInterval(e2eTask), AuditTaskEnabled(maintenanceTask), AuditTaskInterval(maintenanceTask),
				AuditTaskEnabled(referenceTask), AuditTaskInterval(referenceTask)}, "no run is due")

		// A run a crash left running, and one whose pipeline never ran.
		orphan := rt.newRun(t, model.FpRunKindE2E, now)
		assert.Equal(t, 10*time.Minute, AuditTaskInterval(e2eTask), "cached for 15 s")
		rt.log.now.Add(15)
		assert.Equal(t, 15*time.Second, AuditTaskInterval(e2eTask), "an e2e run is due")
		out, err := StartAuditRun(rt.ctx, orphan.Id, now)
		require.NoError(t, err)
		require.True(t, out.Started)
		// A run root cancelled with a slot in flight that no tick finalized,
		// and a drift run cancelled while it ran whose method and baseline
		// cannot be read: it is finalized INCONCLUSIVE without a judgement.
		cancelled := rt.newRun(t, model.FpRunKindE2E, now)
		out, err = StartAuditRun(rt.ctx, cancelled.Id, now)
		require.NoError(t, err)
		require.True(t, out.Started)
		lost := rt.claimPlanned(t, cancelled.Id, LayerFC)
		ok, err := model.CancelFpRun(cancelled.Id, "root")
		require.NoError(t, err)
		require.True(t, ok)
		// Cancelled at the fake clock's time, so the retention keeps its rows.
		require.NoError(t, model.UpdateFpRun(cancelled.Id, map[string]any{"finished_at": now}))
		drift := &model.FpRun{Kind: model.FpRunKindDrift, ModelKey: "model-a", Status: model.FpRunStatusCancelled, StartedAt: now,
			LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpRun(drift))
		day := BudgetDayStart(now)
		unmonitored := insertFinishedRun(t, rt.auditStartFixture, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.5, layers: 2})
		now = rt.log.now.Add(2 * 3600)
		// Runs whose window passed unstarted (an e2e and a channel run), and
		// one still due.
		missed := rt.newRun(t, model.FpRunKindE2E, now-3600)
		missedChannel := &model.FpRun{Kind: model.FpRunKindChannel, Path: model.FpPathChannel, ModelKey: "model-a", ChannelId: 3,
			Status: model.FpRunStatusPending, ScheduledAt: now - 3600, LogIndex: model.FpLogIndexNone}
		require.NoError(t, model.CreateFpRun(missedChannel))
		due := rt.newRun(t, model.FpRunKindConfirm, now+600)
		var daily []int64
		previous := dailyChannelDiagnosis
		dailyChannelDiagnosis = func(_ context.Context, at int64) (int, error) {
			daily = append(daily, at)
			return 2, nil
		}
		t.Cleanup(func() { dailyChannelDiagnosis = previous })

		summary, err := RunMaintenance(rt.ctx, now)
		require.NoError(t, err)
		assert.Equal(t, [6]int{1, 2, 2, 1, 2, 0}, [6]int{summary.RunsInterrupted, summary.CancelledFinalized, summary.RunsMissed,
			summary.RunsReplayed, summary.ChannelDiagnoses, summary.Errors})
		run := rt.run(t, orphan.Id)
		assert.Equal(t, [3]any{model.FpRunStatusFailed, judge.ResultInconclusive, AuditStopInterrupted}, [3]any{run.Status, run.Result, run.DecisionReason})
		assert.Equal(t, [3]string{model.FpRunStatusCancelled, model.FpRunStatusCancelled, model.FpRunStatusPending},
			[3]string{rt.run(t, missed.Id).Status, rt.run(t, missedChannel.Id).Status, rt.run(t, due.Id).Status})

		// The cancelled run is judged and settled by its finalize, with the
		// worst-case charge of its lost slot in the ledger; the drift run
		// is settled with it, and sent nothing to log.
		stopped := rt.run(t, cancelled.Id)
		assert.Equal(t, [3]any{model.FpRunStatusCancelled, judge.ResultInconclusive, AuditStopCancelled},
			[3]any{stopped.Status, stopped.Result, stopped.DecisionReason})
		for _, r := range requireSettled(t, stopped) {
			if r.Id == lost.Id {
				assert.Equal(t, [3]any{model.FpRunRequestStatusFailed, string(failureInterrupted), true}, [3]any{r.Status, r.FailureClass, r.Estimated})
			}
		}
		require.Positive(t, stopped.TokensUsed)
		assert.Len(t, auditEntries(t, cancelled.Id), 1)
		pools, err := model.ListFpBudgetDays(day, day)
		require.NoError(t, err)
		var e2ePool *model.FpBudgetDay
		for i := range pools {
			if pools[i].Pool == model.FpBudgetPoolE2E {
				e2ePool = &pools[i]
			}
		}
		require.NotNil(t, e2ePool)
		assert.Equal(t, [2]int64{run.TokensUsed + stopped.TokensUsed, 0}, [2]int64{e2ePool.SpentTokens, e2ePool.ReservedTokens})
		cancelledDrift := rt.run(t, drift.Id)
		assert.Equal(t, [5]any{model.FpRunStatusCancelled, judge.ResultInconclusive, AuditStopCancelled, now, model.FpLogIndexNone},
			[5]any{cancelledDrift.Status, cancelledDrift.Result, cancelledDrift.DecisionReason, cancelledDrift.SettledAt, cancelledDrift.LogIndex})
		replayed := rt.run(t, unmonitored.Id)
		assert.Equal(t, [2]any{now, model.FpBHStateProvisionalDismissed}, [2]any{replayed.MonitoredAt, replayed.BhState})
		st := modelStatusOf(t, "model-a")
		assert.Equal(t, [3]any{run.FinishedAt, 3, 1}, [3]any{st.LastRunAt, st.Runs7d, st.Pass7d}, "the interrupted and the cancelled run are decided")

		summary, err = RunMaintenance(rt.ctx, now+60)
		require.NoError(t, err)
		assert.Equal(t, [5]int{0, 0, 0, 0, 0}, [5]int{summary.RunsInterrupted, summary.CancelledFinalized, summary.RunsMissed,
			summary.RunsReplayed, summary.RunsSettled}, "nothing is left")
		assert.Equal(t, now, rt.run(t, drift.Id).SettledAt, "settled once")
		assert.Equal(t, []int64{now, now + 60}, daily)

		// A lab instance queues no daily channel diagnosis.
		deps := *configuredDeps.Load()
		deps.E2ELabOrigin = "https://lab.example.com"
		Configure(deps)
		summary, err = RunMaintenance(rt.ctx, now+120)
		require.NoError(t, err)
		assert.Zero(t, summary.ChannelDiagnoses)
		assert.Len(t, daily, 2)

		// The reference task ticks fast while a drift run runs; the e2e task
		// stops without an enabled target or an active e2e run.
		require.NoError(t, model.CreateFpRun(&model.FpRun{Kind: model.FpRunKindDrift, ModelKey: "model-a", Status: model.FpRunStatusRunning,
			StartedAt: now, LogIndex: model.FpLogIndexNone}))
		assert.Equal(t, 15*time.Second, AuditTaskInterval(referenceTask))
		require.NoError(t, model.UpdateFpAuditTarget(rt.target.Id, map[string]any{"enabled": false}))
		rt.log.now.Store(now + 3600)
		assert.Equal(t, [2]any{false, 10 * time.Minute}, [2]any{AuditTaskEnabled(e2eTask), AuditTaskInterval(e2eTask)})
	})
}

// ---------------------------------------------------------------------------
// Channel diagnosis and drift checks (dr §12, §13)
// ---------------------------------------------------------------------------

// channelDiagTest is an audit run fixture whose model has channels to
// diagnose: Deps.ChannelCandidates lists candidates (and records what it was
// asked for), each channel answers as a fake site of its own, and an e2e
// REJECT on the first KBF and FC batches and the LINEUP batch is the
// finding to diagnose.
type channelDiagTest struct {
	*auditRunTest
	candidates []ChannelCandidate
	sites      map[int]*fakeAuditSite
	trigger    *model.FpRun
	mu         sync.Mutex
	listed     []string
}

func newChannelDiagTest(t *testing.T, candidates ...ChannelCandidate) *channelDiagTest {
	t.Helper()
	ct := &channelDiagTest{auditRunTest: newAuditRunTest(t), candidates: candidates, sites: map[int]*fakeAuditSite{}}
	for _, c := range candidates {
		ct.sites[c.ID] = &fakeAuditSite{}
	}
	deps := *configuredDeps.Load()
	deps.ChannelCandidates = func(group, publicModel string) ([]ChannelCandidate, error) {
		ct.mu.Lock()
		defer ct.mu.Unlock()
		ct.listed = append(ct.listed, group+"/"+publicModel)
		return ct.candidates, nil
	}
	deps.NewChannelExecutor = func(id int) (ProbeExecutor, error) {
		if site, ok := ct.sites[id]; ok {
			return site, nil
		}
		return nil, fmt.Errorf("no channel %d", id)
	}
	Configure(deps)
	ct.trigger = insertFinishedRun(t, ct.auditStartFixture, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultReject, p: 1e-6,
		layers: 2, batches: []string{ct.kbf[0], ct.fc[0], ct.lineup}})
	return ct
}

// diagnose asks for the diagnosis of the trigger run's channels.
func (ct *channelDiagTest) diagnose(trigger string, channels ...int) ([]int64, error) {
	return EnqueueChannelDiagnosis(ChannelDiagRequest{ModelKey: "model-a", Trigger: trigger, TriggerRunID: ct.trigger.Id, ChannelIDs: channels})
}

// channelRuns are the channel runs, by id.
func channelRuns(t *testing.T) []model.FpRun {
	t.Helper()
	var runs []model.FpRun
	require.NoError(t, model.DB.Where("kind = ?", model.FpRunKindChannel).Order("id").Find(&runs).Error)
	return runs
}

// runChannels are the channels of runs, in order.
func runChannels(runs []model.FpRun) []int {
	ids := make([]int, len(runs))
	for i, r := range runs {
		ids[i] = r.ChannelId
	}
	return ids
}

// batchUses are the uses of every batch, by batch id.
func batchUses(t *testing.T) map[string]int {
	t.Helper()
	var batches []model.FpProbeBatch
	require.NoError(t, model.DB.Find(&batches).Error)
	uses := map[string]int{}
	for _, b := range batches {
		uses[b.BatchId] = b.Uses
	}
	return uses
}

// setBatchStatus moves a batch to status.
func setBatchStatus(t *testing.T, batchID, status string) {
	t.Helper()
	require.NoError(t, model.DB.Model(&model.FpProbeBatch{}).Where("batch_id = ?", batchID).Update("status", status).Error)
}

// TestChannelDiagnosis checks the channel diagnosis (dr §12, §21 item 12)
// on the configured database: the candidates by priority and weight, the
// caps per finding (0 turns it off; a run the budget refused at its start
// does not count), two concurrent requests that queue
// each channel once, the trigger run's KBF and FC batches without a use, a
// revealed batch's layer skipped, a finalize that fails closed while the
// channel label cannot be made, runs judged and logged with the anonymous
// label and no effect on the model's state, BH or e-value, the incident
// action entry with the label and the audit entry's index (never the
// channel id), the channel_reject notice and the admin view, and the daily
// round robin once per UTC day, in which a run cancelled before it started
// is no diagnosis.
func TestChannelDiagnosis(t *testing.T) {
	ctx := context.Background()

	t.Run("queue: order, caps and concurrent requests", func(t *testing.T) {
		ct := newChannelDiagTest(t, ChannelCandidate{ID: 11, Priority: 0, Weight: 9}, ChannelCandidate{ID: 14, Priority: 5, Weight: 4},
			ChannelCandidate{ID: 12, Priority: 5, Weight: 1}, ChannelCandidate{ID: 13, Priority: 5, Weight: 4}, ChannelCandidate{ID: 12, Priority: 5, Weight: 1})
		ordered := orderChannelCandidates(ct.candidates)
		assert.Equal(t, []int{13, 14, 12, 11}, slices.Collect(func(yield func(int) bool) {
			for _, c := range ordered {
				if !yield(c.ID) {
					return
				}
			}
		}), "by priority and weight (descending), then id, each once")
		now := ct.log.now.Load()

		// 0 channels turns the diagnosis off: nothing is queued, the
		// pipeline's seam stays silent and a manual request is refused.
		setFingerprintOptions(t, map[string]string{"channel_diag_max_channels": "0"})
		ids, err := ct.diagnose(model.FpTriggerReject)
		require.NoError(t, err)
		assert.Empty(t, ids)
		require.NoError(t, queueChannelDiagnosis("model-a", model.FpTriggerReject, ct.trigger.Id))
		_, err = ct.diagnose(model.FpTriggerManual)
		require.EqualError(t, err, "No channel can be diagnosed for model model-a")
		assert.Empty(t, channelRuns(t))

		// Two requests for one finding at once: the status row lock
		// serializes them, and the cap holds for the finding.
		setFingerprintOptions(t, map[string]string{"channel_diag_max_channels": "2"})
		queued := make([][]int64, 2)
		var wg sync.WaitGroup
		for i := range queued {
			wg.Go(func() {
				ids, err := ct.diagnose(model.FpTriggerReject)
				assert.NoError(t, err)
				queued[i] = ids
			})
		}
		wg.Wait()
		runs := channelRuns(t)
		require.Len(t, runs, 2)
		assert.ElementsMatch(t, []int64{runs[0].Id, runs[1].Id}, slices.Concat(queued...), "two runs, from one of the requests")
		assert.ElementsMatch(t, []int{13, 14}, runChannels(runs), "the first two candidates, each once")
		assert.Equal(t, []string{auditDefaultGroup + "/public-a", auditDefaultGroup + "/public-a"}, ct.listed,
			"the candidates of the audit target's group and public name")
		for _, r := range runs {
			var batchIDs []string
			require.NoError(t, common.UnmarshalJsonStr(string(r.BatchIds), &batchIDs))
			assert.Equal(t, []string{ct.kbf[0], ct.fc[0]}, batchIDs, "the trigger run's KBF and FC batches")
			assert.Equal(t, [8]any{model.FpPathChannel, model.FpRunStatusPending, model.FpTriggerReject, "fp_runs:" + strconv.FormatInt(ct.trigger.Id, 10),
				model.FpBudgetLineChannelDiag, ct.target.Id, now, model.FpLogIndexNone},
				[8]any{r.Path, r.Status, r.TriggerKind, r.TriggerRef, r.BudgetLine, r.AuditTargetId, r.CreatedAt, r.LogIndex})
			assert.True(t, r.ScheduledAt >= now && r.ScheduledAt <= now+channelDiagDelaySeconds, "starts within 10 minutes: %d", r.ScheduledAt-now)
		}

		// The finding's channels are diagnosed: another request queues none,
		// a manual one for the third channel is refused at the cap and
		// queued above it, and a channel that is not a candidate is refused.
		ids, err = ct.diagnose(model.FpTriggerPending)
		require.NoError(t, err)
		assert.Empty(t, ids)
		_, err = ct.diagnose(model.FpTriggerManual, 12)
		require.EqualError(t, err, "No channel can be diagnosed for model model-a")
		_, err = ct.diagnose(model.FpTriggerManual, 99)
		require.EqualError(t, err, "Invalid parameters")
		setFingerprintOptions(t, map[string]string{"channel_diag_max_channels": "3"})
		ids, err = ct.diagnose(model.FpTriggerManual, 12, 13)
		require.NoError(t, err)
		require.Len(t, ids, 1, "channel 13 is running")
		assert.Equal(t, 12, getFpRun(t, ids[0]).ChannelId)

		// A run the budget refuses at its start diagnosed nothing: its
		// channel is queued again for the finding, and the cap does not
		// count it.
		setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "1"})
		refused := getFpRun(t, ids[0])
		out, err := StartChannelRun(ctx, refused.Id, refused.ScheduledAt)
		require.NoError(t, err)
		assert.Equal(t, [2]any{true, AuditGateBudget}, [2]any{out.Cancelled, out.Reason})
		refused = getFpRun(t, refused.Id)
		assert.Equal(t, [3]any{model.FpRunStatusCancelled, AuditGateBudget, int64(0)}, [3]any{refused.Status, refused.DecisionReason, refused.StartedAt})
		setFingerprintOptions(t, map[string]string{"daily_e2e_token_budget": "3000000"})
		ids, err = ct.diagnose(model.FpTriggerManual, 12)
		require.NoError(t, err)
		require.Len(t, ids, 1)
		assert.Equal(t, 12, getFpRun(t, ids[0]).ChannelId)

		// Invalid requests and a lab instance are refused.
		_, err = EnqueueChannelDiagnosis(ChannelDiagRequest{ModelKey: "model-a", Trigger: "weekly"})
		require.Error(t, err)
		lab := *configuredDeps.Load()
		lab.E2ELabOrigin = "http://lab.example.test"
		Configure(lab)
		_, err = ct.diagnose(model.FpTriggerManual)
		require.ErrorIs(t, err, ErrChannelDiagOnLabInstance)
		require.NoError(t, queueChannelDiagnosis("model-a", model.FpTriggerReject, ct.trigger.Id), "silent on a lab instance")
		assert.Len(t, channelRuns(t), 4)
	})

	t.Run("runs: judged and logged with the label, no state effect", func(t *testing.T) {
		ct := newChannelDiagTest(t, ChannelCandidate{ID: 21, Priority: 1}, ChannelCandidate{ID: 22})
		ct.sites[22].substitute = true
		setFingerprintOptions(t, map[string]string{"channel_diag_max_channels": "2"})
		var piped []int64
		ct.pipeline(t, &piped)
		incident := &model.FpIncident{ModelKey: "model-a", OpenedAt: ct.log.now.Load(), LogIndexes: "[]"}
		require.NoError(t, model.CreateFpIncidentTx(model.DB, incident))
		ids, err := ct.diagnose(model.FpTriggerReject)
		require.NoError(t, err)
		require.Len(t, ids, 2)
		status, uses := modelStatusOf(t, "model-a"), batchUses(t)
		_, stateIndexes := stateChangeEntries(t, "model-a")

		ct.log.now.Add(channelDiagDelaySeconds)
		total := ct.runToEnd(t, model.FpRunKindChannel, ids[0])
		total2 := ct.runToEnd(t, model.FpRunKindChannel, ids[1])
		assert.Equal(t, 2, total.RunsStarted+total2.RunsStarted)
		assert.Zero(t, total.Errors+total2.Errors)
		assert.Empty(t, piped, "a channel run never enters the post-audit pipeline")

		labels := map[int]string{}
		for _, id := range []int{21, 22} {
			label, err := ChannelLabel(model.DB, id)
			require.NoError(t, err)
			labels[id] = label
		}
		results := map[int]string{}
		for _, id := range ids {
			run := ct.run(t, id)
			results[run.ChannelId] = run.Result
			requireSettled(t, run)
			assert.Equal(t, [4]any{model.FpRunStatusSucceeded, model.FpBHStateNone, 0.0, ct.baseline.Id},
				[4]any{run.Status, run.BhState, run.EValue, run.BaselineId}, "no BH and no e-value")
			assert.Zero(t, run.MonitoredAt)
			assert.Positive(t, run.TokensUsed)
			var batchIDs []string
			require.NoError(t, common.UnmarshalJsonStr(string(run.BatchIds), &batchIDs))
			assert.Equal(t, []string{ct.kbf[0], ct.fc[0]}, batchIDs)
			entries := auditEntries(t, id)
			require.Len(t, entries, 1)
			body := entries[0]
			assert.Equal(t, [5]any{model.FpRunKindChannel, model.FpPathChannel, labels[run.ChannelId], run.Result, run.LogIndex >= 0},
				[5]any{body.Kind, body.Path, body.ChannelLabel, body.Result, true})
			require.Len(t, body.Batches, 2)
			rows, err := model.ListFpProbeResults(id, "", "")
			require.NoError(t, err)
			require.NotEmpty(t, rows)
			for _, r := range rows {
				assert.Equal(t, sourceChannel, r.Source)
			}
		}
		assert.Equal(t, map[int]string{21: judge.ResultPass, 22: judge.ResultReject}, results)
		assert.Equal(t, uses, batchUses(t), "no batch use: the items were already exposed")
		assert.Equal(t, status, modelStatusOf(t, "model-a"), "the model's state is untouched")
		_, after := stateChangeEntries(t, "model-a")
		assert.Equal(t, stateIndexes, after, "no state_change entry")
		assert.Empty(t, pendingConfirms(t, "model-a"))

		// The REJECT is an action of the open incident, by label.
		reject := ct.run(t, ids[slices.IndexFunc(ids, func(id int64) bool { return ct.run(t, id).ChannelId == 22 })])
		bodies, _ := incidentEntries(t, incident.Id)
		require.Len(t, bodies, 1)
		assert.Equal(t, IncidentBody{IncidentID: incident.Id, Model: "model-a", Event: IncidentEventAction, At: bodies[0].At,
			Action: IncidentActionChannelDiagnosis, ChannelLabel: labels[22], AuditLogIndex: reject.LogIndex, Result: judge.ResultReject}, bodies[0])
		for _, e := range requireLogConsistent(t) {
			assert.NotContains(t, string(e.CanonicalJSON), "channel_id", "entry %d", e.LogIndex)
		}
		stored, err := model.GetFpIncident(incident.Id)
		require.NoError(t, err)
		assert.Contains(t, string(stored.Actions), labels[22])
		assert.NotContains(t, string(stored.Actions), "channel_id")
		assert.Contains(t, noticeDetail(t, NoticeChannelReject, "channel:22:model-a"), fmt.Sprintf(`"Run":%d`, reject.Id))
		assert.Empty(t, noticeDetail(t, NoticeChannelReject, "channel:21:model-a"))

		// The admin view lists the latest run of each channel.
		view, err := ListChannelDiagnoses(ct.target.Id)
		require.NoError(t, err)
		require.Len(t, view, 2)
		assert.Equal(t, [4]any{21, judge.ResultPass, 22, judge.ResultReject}, [4]any{view[0].ChannelID, view[0].Result, view[1].ChannelID, view[1].Result})
		require.NotNil(t, view[1].KBFP)
		assert.Equal(t, model.FpTriggerReject, view[1].Trigger)
		_, err = ListChannelDiagnoses(ct.target.Id + 100)
		require.EqualError(t, err, fmt.Sprintf("Audit target %d was not found", ct.target.Id+100))
	})

	t.Run("revealed batch and a label that cannot be made", func(t *testing.T) {
		ct := newChannelDiagTest(t, ChannelCandidate{ID: 31}, ChannelCandidate{ID: 32})
		ids, err := ct.diagnose(model.FpTriggerManual, 31)
		require.NoError(t, err)
		require.Len(t, ids, 1)
		setBatchStatus(t, ct.fc[0], model.FpBatchStatusRevealed)
		now := ct.log.now.Add(channelDiagDelaySeconds)
		out, err := StartChannelRun(ctx, ids[0], now)
		require.NoError(t, err)
		require.True(t, out.Started)
		assert.Equal(t, map[string]string{LayerFC: AuditSkipBatchRevealed}, out.Skipped)
		run := ct.run(t, ids[0])
		assert.Equal(t, map[string]string{LayerFC: AuditSkipBatchRevealed}, ct.record(t, run).Skipped)
		rows, err := model.ListFpRunRequests(run.Id)
		require.NoError(t, err)
		layers := map[string]int{}
		for _, r := range rows {
			layers[r.Layer]++
		}
		assert.Equal(t, map[string]int{LayerL1: 6, LayerKBF: 3}, layers, "one L1 round and the KBF batch once, no FC")

		// The finalize fails closed while the label key does not match its
		// commitment, and logs the run once it does.
		state, err := model.GetFpLogState(model.DB)
		require.NoError(t, err)
		setCommitment := func(value string) {
			require.NoError(t, model.DB.Model(&model.FpLogState{}).Where("id = ?", model.FpLogStateID).Update("label_key_commitment", value).Error)
		}
		setCommitment(strings.Repeat("0", 64))
		failed := false
		for range 40 {
			if s := ct.tick(t, model.FpRunKindChannel); s.Errors > 0 {
				failed = true
				break
			}
		}
		require.True(t, failed, "the finalize failed")
		run = ct.run(t, ids[0])
		assert.Equal(t, [2]any{model.FpRunStatusRunning, model.FpLogIndexNone}, [2]any{run.Status, run.LogIndex})
		assert.Empty(t, auditEntries(t, run.Id))
		setCommitment(state.LabelKeyCommitment)
		ct.runToEnd(t, model.FpRunKindChannel, run.Id)
		run = ct.run(t, ids[0])
		label, err := ChannelLabel(model.DB, 31)
		require.NoError(t, err)
		entries := auditEntries(t, run.Id)
		require.Len(t, entries, 1)
		assert.Equal(t, label, entries[0].ChannelLabel)
		assert.Equal(t, [2]any{model.FpRunStatusSucceeded, LayerKBF}, [2]any{run.Status, entries[0].Layers[0].Layer})

		// With both batches revealed nothing is left to compare.
		setBatchStatus(t, ct.kbf[0], model.FpBatchStatusRevealed)
		ids, err = ct.diagnose(model.FpTriggerManual, 32)
		require.NoError(t, err, "the queue does not check the batches of a request")
		out, err = StartChannelRun(ctx, ids[0], ct.log.now.Load())
		require.NoError(t, err)
		assert.True(t, out.Cancelled)
		assert.Equal(t, AuditGateNoFreshBatches, ct.run(t, ids[0]).DecisionReason)
	})

	t.Run("daily round robin", func(t *testing.T) {
		ct := newChannelDiagTest(t, ChannelCandidate{ID: 41}, ChannelCandidate{ID: 42}, ChannelCandidate{ID: 43})
		// The latest run passed, so the maintenance's state refresh queues
		// no diagnosis of a finding.
		require.NoError(t, model.UpdateFpRun(ct.trigger.Id, map[string]any{"result": judge.ResultPass}))
		setFingerprintOptions(t, map[string]string{"channel_diag_daily_per_model": "2"})
		summary, err := RunMaintenance(ctx, ct.log.now.Load())
		require.NoError(t, err)
		assert.Equal(t, 2, summary.ChannelDiagnoses)
		day1 := channelRuns(t)
		assert.Equal(t, []int{41, 42}, runChannels(day1))
		for _, r := range day1 {
			assert.Equal(t, [2]string{model.FpTriggerDaily, "fp_runs:" + strconv.FormatInt(ct.trigger.Id, 10)}, [2]string{r.TriggerKind, r.TriggerRef},
				"the model's latest decided e2e run")
		}
		// Channel 42 is diagnosed; channel 41's run is cancelled before it
		// starts, so it diagnosed nothing.
		cancelled, err := model.CancelFpRun(day1[0].Id, AuditStopCancelled)
		require.NoError(t, err)
		require.True(t, cancelled)
		ct.log.now.Add(channelDiagDelaySeconds)
		ct.runToEnd(t, model.FpRunKindChannel, day1[1].Id)
		assert.Equal(t, model.FpRunStatusSucceeded, getFpRun(t, day1[1].Id).Status)
		summary, err = RunMaintenance(ctx, ct.log.now.Add(3600))
		require.NoError(t, err)
		assert.Zero(t, summary.ChannelDiagnoses, "once per UTC day")
		n, err := DailyChannelDiagnosis(ctx, ct.log.now.Load())
		require.NoError(t, err)
		assert.Zero(t, n)

		// The next day the channels never diagnosed come first, in
		// candidate order, then the one diagnosed longest ago, on the new
		// latest run.
		ct.log.now.Store(BudgetDayStart(ct.log.now.Load()) + budgetDaySeconds + 3600)
		latest := insertFinishedRun(t, ct.auditStartFixture, finishedRun{kind: model.FpRunKindE2E, result: judge.ResultPass, p: 0.5, layers: 2,
			batches: []string{ct.kbf[1], ct.fc[1]}})
		setFingerprintOptions(t, map[string]string{"channel_diag_daily_per_model": "3"})
		n, err = DailyChannelDiagnosis(ctx, ct.log.now.Load())
		require.NoError(t, err)
		assert.Equal(t, 3, n)
		day2 := channelRuns(t)[2:]
		assert.Equal(t, []int{41, 43, 42}, runChannels(day2))
		assert.Equal(t, "fp_runs:"+strconv.FormatInt(latest.Id, 10), day2[0].TriggerRef)

		// A day whose latest run used a batch that is no longer active or
		// retired is skipped, as is every day with daily diagnoses off.
		setBatchStatus(t, ct.kbf[1], model.FpBatchStatusRevealed)
		ct.log.now.Add(budgetDaySeconds)
		n, err = DailyChannelDiagnosis(ctx, ct.log.now.Load())
		require.NoError(t, err)
		assert.Zero(t, n)
		setBatchStatus(t, ct.kbf[1], model.FpBatchStatusActive)
		setFingerprintOptions(t, map[string]string{"channel_diag_daily_per_model": "0"})
		n, err = DailyChannelDiagnosis(ctx, ct.log.now.Load())
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}

// fakeDriftReference is a baseline's reference as a drift check sees it:
// it answers the probes as its fake site does (honestly, or as another
// model) and counts the L1 strings on its free counting endpoint as the
// baseline's vector, or other counts with l1Changed.
type fakeDriftReference struct {
	site      *fakeAuditSite
	l1Changed bool
	fail      bool
	counts    atomic.Int64
}

func (r *fakeDriftReference) Do(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	return r.site.Do(ctx, req)
}

func (r *fakeDriftReference) CountInputTokens(_ context.Context, req ProbeRequest) (int, error) {
	r.counts.Add(1)
	text := req.Messages[len(req.Messages)-1].Content
	for i, l1 := range probe.L1Strings {
		if text == l1.Text {
			if r.l1Changed {
				return 5 + 2*i, nil
			}
			return 5 + i, nil
		}
	}
	return 0, fmt.Errorf("not an L1 string: %q", text)
}

// driftTest is an audit run fixture whose drift checks run on ref, with
// five FC answers per question (a quarter of 20 reference samples), every
// root notice sent counted by type (none reaches a root user while
// dropNotices is set).
type driftTest struct {
	*auditRunTest
	ref *fakeDriftReference
	// dropNotices makes every root notice reach no root user.
	dropNotices atomic.Bool
	mu          sync.Mutex
	notices     map[string]int
}

func newDriftTest(t *testing.T) *driftTest {
	t.Helper()
	dt := &driftTest{auditRunTest: newAuditRunTest(t), ref: &fakeDriftReference{site: &fakeAuditSite{}}, notices: map[string]int{}}
	setFingerprintOptions(t, map[string]string{"fc_reference_samples": "20"})
	deps := *configuredDeps.Load()
	deps.NewExecutor = func(*model.FpReference) (ProbeExecutor, error) {
		if dt.ref.fail {
			return nil, errors.New("the reference cannot be reached")
		}
		return dt.ref, nil
	}
	deps.NotifyRoot = func(kind string, _ func(string) (string, string)) int {
		if dt.dropNotices.Load() {
			return 0
		}
		dt.mu.Lock()
		defer dt.mu.Unlock()
		dt.notices[kind]++
		return 1
	}
	Configure(deps)
	return dt
}

// sent is how many root notices of kind were sent.
func (dt *driftTest) sent(kind string) int {
	dt.mu.Lock()
	defer dt.mu.Unlock()
	return dt.notices["fingerprint_"+kind]
}

// driftEntries are the drift entries about a baseline and their indexes.
func driftEntries(t *testing.T, baselineID int64) ([]DriftBody, []int64) {
	t.Helper()
	var bodies []DriftBody
	var indexes []int64
	for _, e := range requireLogConsistent(t) {
		if e.Type == string(LogEntryDrift) && e.Subject == baselineSubject(baselineID) {
			bodies, indexes = append(bodies, logEntryBody[DriftBody](t, e)), append(indexes, e.LogIndex)
		}
	}
	return bodies, indexes
}

// TestDriftCheck checks the drift task (dr §13, §21 item 11) on the
// configured database: an honest reference keeps the baseline fresh
// (verified_at and drift_run_id) with a fresh drift entry; a changed L1
// recount (hard evidence) or a drifted reference (the KBF and FC tests
// against the registered values) makes it stale (stale_at, stale_reason)
// with a stale entry whose index is written back on the run, one
// baseline_stale notice, sent again by the maintenance when it reached no
// root user and as a weekly reminder, and the model's baseline_stale state,
// and creates no registration run; a drift run never gets an audit entry,
// sends on the reference pool only and counts L1 free. The schedule: due
// after the interval, a day after a check that did not pass, one check at
// a time, postponed a day by the reference budget, and drift_failed after
// two INCONCLUSIVE checks in a row. An e2e audit leaves the reference room
// of the checks due on its day.
func TestDriftCheck(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name                     string
		substitute, l1Changed    bool
		result, decision, reason string
		hard                     []string
		// noticeDropped: the baseline_stale notice of the finalize reaches
		// no root user.
		noticeDropped bool
	}{
		{"honest reference", false, false, judge.ResultPass, DriftDecisionFresh, "valid_layers", []string{}, false},
		{"L1 recount changed", false, true, judge.ResultReject, DriftDecisionStale, "hard_evidence", []string{driftHardL1Changed}, true},
		{"drifted reference", true, false, judge.ResultReject, DriftDecisionStale, "p_audit_below_alpha", []string{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dt := newDriftTest(t)
			dt.ref.site.substitute, dt.ref.l1Changed = tc.substitute, tc.l1Changed
			dt.dropNotices.Store(tc.noticeDropped)
			id, created, err := EnqueueDriftCheck(dt.baseline.Id)
			require.NoError(t, err)
			require.True(t, created)
			again, created, err := EnqueueDriftCheck(dt.baseline.Id)
			require.NoError(t, err)
			assert.Equal(t, [2]any{id, false}, [2]any{again, created}, "one check of a baseline at a time")
			_, _, err = EnqueueDriftCheck(dt.baseline.Id + 1000)
			require.EqualError(t, err, "Invalid ID")

			total := dt.runToEnd(t, model.FpRunKindDrift, id)
			assert.Equal(t, [2]int{1, 0}, [2]int{total.RunsStarted, total.Errors})
			run := dt.run(t, id)
			assert.Equal(t, [7]any{model.FpRunStatusSucceeded, tc.result, tc.reason, model.FpPathReference, model.FpBudgetLineDrift, dt.reference.Id,
				model.FpTriggerManual}, [7]any{run.Status, run.Result, run.DecisionReason, run.Path, run.BudgetLine, run.ReferenceId, run.TriggerKind})
			rows := requireSettled(t, run)
			l1Rows := 0
			for _, r := range rows {
				assert.Equal(t, model.FpSlotRoleReference, r.SlotRole, "row %d", r.Seq)
				if r.Layer == LayerL1 {
					l1Rows++
					assert.Zero(t, r.CostUsd, "the L1 recount is counted free")
				}
			}
			assert.Equal(t, int64(l1Rows), dt.ref.counts.Load())
			assert.Equal(t, len(probe.L1Strings), l1Rows, "every string of the baseline's vector once")
			assert.Zero(t, run.TokensUsed, "nothing on the audited side")
			assert.Positive(t, run.RefTokensUsed)
			record := dt.record(t, run)
			assert.Equal(t, tc.hard, record.Decision.HardEvidence)
			require.NotNil(t, record.Drift)
			require.NotNil(t, record.Drift.L1)
			assert.Equal(t, [2]int{l1Rows, l1Rows}, [2]int{record.Drift.L1.Planned, record.Drift.L1.Valid})
			assert.Equal(t, tc.l1Changed, len(record.Drift.L1.Changed) > 0)
			require.NotNil(t, record.Drift.KBF)
			assert.Equal(t, [3]any{0.08, 9, tc.substitute}, [3]any{record.Drift.KBF.P0Registered, record.Drift.KBF.N, record.Drift.KBF.K == 9})

			// One drift entry about the baseline, its index on the run; never
			// an audit entry.
			bodies, indexes := driftEntries(t, dt.baseline.Id)
			require.Len(t, bodies, 1)
			body := bodies[0]
			assert.Equal(t, indexes[0], run.LogIndex)
			assert.Equal(t, [5]any{"model-a", id, tc.decision, run.FinishedAt, dt.version},
				[5]any{body.Model, body.RunID, body.Decision, body.CheckedAt, body.MethodVersion})
			require.NotNil(t, body.PDrift)
			layers := map[string]AuditLayer{}
			for _, l := range body.Layers {
				layers[l.Layer] = l
			}
			assert.Equal(t, [3]bool{true, true, true}, [3]bool{layers[LayerKBF].Valid, layers[LayerFC].Valid, layers[LayerL1].Valid})
			assert.Equal(t, AuditModeHard, layers[LayerL1].Role)
			assert.Empty(t, auditEntries(t, id))
			var registrations int64
			require.NoError(t, model.DB.Model(&model.FpRun{}).Where("kind = ?", model.FpRunKindBaseline).Count(&registrations).Error)
			assert.Zero(t, registrations, "no registration run is created")

			baseline, err := model.GetFpBaseline(dt.baseline.Id)
			require.NoError(t, err)
			subject := baselineSubject(dt.baseline.Id)
			if tc.result == judge.ResultPass {
				assert.Equal(t, [5]any{model.FpBaselineStatusActive, run.FinishedAt, id, int64(0), ""},
					[5]any{baseline.Status, baseline.VerifiedAt, baseline.DriftRunId, baseline.StaleAt, baseline.StaleReason})
				assert.Zero(t, dt.sent(NoticeBaselineStale))
				n, err := PlanDriftChecks(dt.log.now.Load())
				require.NoError(t, err)
				assert.Zero(t, n, "fresh for another interval")
				return
			}
			assert.Equal(t, [4]any{model.FpBaselineStatusStale, run.FinishedAt, model.FpBaselineStaleReasonDriftReject, int64(0)},
				[4]any{baseline.Status, baseline.StaleAt, baseline.StaleReason, baseline.VerifiedAt})
			st := modelStatusOf(t, "model-a")
			assert.Equal(t, [2]string{judge.StateInsufficient, "baseline_stale"}, [2]string{st.State, st.Reason})
			_, _, err = EnqueueDriftCheck(dt.baseline.Id)
			require.EqualError(t, err, "Model model-a has no baseline that can be audited")

			// The baseline_stale notice: sent once, by the finalize or, when
			// that one reached no root user, by the next maintenance run;
			// then at most weekly as a reminder while the baseline is stale.
			maintain := func() {
				t.Helper()
				_, err := RunMaintenance(ctx, dt.log.now.Load())
				require.NoError(t, err)
			}
			if tc.noticeDropped {
				assert.Zero(t, dt.sent(NoticeBaselineStale))
				dt.dropNotices.Store(false)
				maintain()
			}
			assert.Equal(t, 1, dt.sent(NoticeBaselineStale))
			assert.Contains(t, noticeDetail(t, NoticeBaselineStale, subject), `"Reason":"drift_reject"`)
			afterDrift(ctx, id, true, dt.log.now.Load())
			maintain()
			assert.Equal(t, 1, dt.sent(NoticeBaselineStale), "the notice is deduplicated")
			dt.log.now.Add(7 * secondsPerDay)
			maintain()
			assert.Equal(t, 2, dt.sent(NoticeBaselineStale), "the weekly reminder")
		})
	}

	t.Run("schedule, postponement and repeated INCONCLUSIVE checks", func(t *testing.T) {
		dt := newDriftTest(t)
		resetAuditTaskCache()
		t.Cleanup(resetAuditTaskCache)
		referenceTask := model.SystemTaskTypeFingerprintReference
		now := dt.log.now.Load()
		due := dt.baseline.CapturedAt + 7*secondsPerDay
		for _, at := range []int64{now, due - 1} {
			n, err := PlanDriftChecks(at)
			require.NoError(t, err)
			assert.Zero(t, n, "not due at %d", at)
		}
		n, err := PlanDriftChecks(due)
		require.NoError(t, err)
		assert.Equal(t, 2, n, "both active baselines")
		n, err = PlanDriftChecks(due)
		require.NoError(t, err)
		assert.Zero(t, n, "each has a check pending")
		var planned []model.FpRun
		require.NoError(t, model.DB.Where("kind = ?", model.FpRunKindDrift).Order("id").Find(&planned).Error)
		require.Len(t, planned, 2)
		for _, r := range planned {
			assert.Equal(t, [3]any{model.FpTriggerScheduled, due, model.FpRunStatusPending}, [3]any{r.TriggerKind, r.ScheduledAt, r.Status})
			require.NoError(t, model.UpdateFpRun(r.Id, map[string]any{"status": model.FpRunStatusCancelled, "finished_at": due + 100}))
		}
		n, err = PlanDriftChecks(due + 100 + driftRetrySeconds - 1)
		require.NoError(t, err)
		assert.Zero(t, n, "a day after a check that did not pass")
		n, err = PlanDriftChecks(due + 100 + driftRetrySeconds)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		require.NoError(t, model.DB.Model(&model.FpRun{}).Where("kind = ? AND status = ?", model.FpRunKindDrift, model.FpRunStatusPending).
			Updates(map[string]any{"status": model.FpRunStatusCancelled, "finished_at": now}).Error)

		// The reference budget postpones a check by a day.
		assert.Equal(t, time.Hour, AuditTaskInterval(referenceTask), "no check due")
		id, _, err := EnqueueDriftCheck(dt.baseline.Id)
		require.NoError(t, err)
		dt.log.now.Add(auditTaskDueTTL)
		assert.Equal(t, 15*time.Second, AuditTaskInterval(referenceTask), "a check is due")
		setFingerprintOptions(t, map[string]string{"daily_reference_token_budget": "1"})
		summary, err := RunReferenceTask(ctx, nil)
		require.NoError(t, err)
		assert.Equal(t, [3]int{0, 0, 1}, [3]int{summary.RunsPlanned, summary.RunsStarted, summary.RunsDeferred})
		run := dt.run(t, id)
		assert.Equal(t, [2]any{model.FpRunStatusPending, dt.log.now.Load() + driftRetrySeconds}, [2]any{run.Status, run.ScheduledAt})
		setFingerprintOptions(t, map[string]string{"daily_reference_token_budget": "500000"})

		// Two checks in a row that cannot reach the reference: INCONCLUSIVE
		// without an entry, and drift_failed after the second.
		dt.ref.fail = true
		require.NoError(t, model.UpdateFpRun(id, map[string]any{"scheduled_at": dt.log.now.Load()}))
		dt.runToEnd(t, model.FpRunKindDrift, id)
		first := dt.run(t, id)
		assert.Equal(t, [4]any{judge.ResultInconclusive, 0, model.FpLogIndexNone, 0},
			[4]any{first.Result, first.ProbesSent, first.LogIndex, dt.sent(NoticeDriftFailed)})
		second, _, err := EnqueueDriftCheck(dt.baseline.Id)
		require.NoError(t, err)
		dt.runToEnd(t, model.FpRunKindDrift, second)
		last := dt.run(t, second)
		assert.Equal(t, judge.ResultInconclusive, last.Result)
		assert.Equal(t, 1, dt.sent(NoticeDriftFailed))
		assert.Contains(t, noticeDetail(t, NoticeDriftFailed, baselineSubject(dt.baseline.Id)), `"Class":"`+last.DecisionReason+`"`)
		logged, _ := driftEntries(t, dt.baseline.Id)
		assert.Empty(t, logged, "a check that sent nothing is not logged")
		baseline, err := model.GetFpBaseline(dt.baseline.Id)
		require.NoError(t, err)
		assert.Equal(t, [2]any{model.FpBaselineStatusActive, int64(0)}, [2]any{baseline.Status, baseline.VerifiedAt})
		_, active, err := driftSchedule(model.DB, baseline, 7*secondsPerDay)
		require.NoError(t, err)
		assert.Nil(t, active)
		nextDue, _, err := driftSchedule(model.DB, baseline, 7*secondsPerDay)
		require.NoError(t, err)
		assert.Equal(t, max(due, last.FinishedAt+driftRetrySeconds), nextDue)

		// A check stopped with a count in flight: the lost count is charged
		// nothing, and the check is logged INCONCLUSIVE without p_drift.
		dt.ref.fail = false
		third, _, err := EnqueueDriftCheck(dt.baseline.Id)
		require.NoError(t, err)
		out, err := StartDriftRun(ctx, third, dt.log.now.Load())
		require.NoError(t, err)
		require.True(t, out.Started)
		lost := dt.claimPlanned(t, third, LayerL1)
		require.NoError(t, FinalizeAuditRunStopped(ctx, third, AuditStopInterrupted))
		stopped := dt.run(t, third)
		for _, r := range requireSettled(t, stopped) {
			if r.Id == lost.Id {
				assert.Equal(t, [3]any{model.FpRunRequestStatusFailed, int64(0), 0.0}, [3]any{r.Status, r.InputTokens + r.OutputTokens, r.CostUsd})
			}
		}
		assert.Equal(t, [4]any{model.FpRunStatusFailed, judge.ResultInconclusive, 1, AuditStopInterrupted},
			[4]any{stopped.Status, stopped.Result, stopped.ProbesSent, stopped.DecisionReason})
		bodies, indexes := driftEntries(t, dt.baseline.Id)
		require.Len(t, bodies, 1)
		assert.Equal(t, [3]any{DriftDecisionInconclusive, (*float64)(nil), stopped.LogIndex}, [3]any{bodies[0].Decision, bodies[0].PDrift, indexes[0]})
	})

	t.Run("an e2e audit leaves the reference room of the checks due", func(t *testing.T) {
		dt := newDriftTest(t)
		// The default sample size: 75 FC answers per question.
		setFingerprintOptions(t, map[string]string{"fc_reference_samples": "300"})
		now := dt.log.now.Load()
		start := func() StartOutcome {
			t.Helper()
			run := dt.newRun(t, model.FpRunKindE2E, now)
			out, err := StartAuditRun(ctx, run.Id, now)
			require.NoError(t, err)
			require.True(t, out.Started)
			return out
		}

		// No check falls due today: the reference part of an audit is
		// admitted.
		first := start()
		require.True(t, first.Admission.RefAdmitted)
		assert.Empty(t, first.Skipped)
		refPart := first.Admission.RefReserved.Tokens
		require.Positive(t, refPart)

		// The reference pool has room for two such parts, but a check of
		// model-a's baseline is due today: the next audit starts without
		// its LINEUP and L0 slots.
		drift, created, err := EnqueueDriftCheck(dt.baseline.Id)
		require.NoError(t, err)
		require.True(t, created)
		ahead, err := driftDueAhead(now)
		require.NoError(t, err)
		require.Greater(t, ahead.Tokens, 2*refPart, "the check due outweighs the audit's reference part")
		setFingerprintOptions(t, map[string]string{"daily_reference_token_budget": strconv.FormatInt(3*refPart, 10)})
		second := start()
		assert.False(t, second.Admission.RefAdmitted)
		assert.Equal(t, map[string]string{LayerLineup: AuditSkipBudget, LayerL0: AuditSkipBudget}, second.Skipped)
		assert.Zero(t, second.Admission.RefReserved)

		// Without a check due the same room admits it.
		cancelled, err := model.CancelFpRun(drift, AuditStopCancelled)
		require.NoError(t, err)
		require.True(t, cancelled)
		third := start()
		assert.True(t, third.Admission.RefAdmitted)
		assert.Empty(t, third.Skipped)
	})
}

// ---------------------------------------------------------------------------
// Anchors
// ---------------------------------------------------------------------------

// The anchor tests name their hosts under example.test, since the settings
// accept public DNS names on port 443 only, and route every host to one TLS
// test server (useAnchorTestNet).
const (
	anchorTestRekorURL    = "https://rekor.example.test"
	anchorTestRekorHost   = "rekor.example.test"
	anchorTestUpgradeHost = "upgrade.example.test"
	anchorTestEvilHost    = "evil.example.test"
	// fakeRekorTreeID prefixes the fake Rekor's uuids; its checkpoints name
	// the tree by the same id in decimal.
	fakeRekorTreeID      = "0123456789abcdef"
	fakeRekorTreeDecimal = "81985529216486895"
	// fakeRekorIndexOffset is the global log index of the fake Rekor's
	// shard index 0.
	fakeRekorIndexOffset = int64(1_000_000)
)

var (
	anchorTestCalendarHosts = []string{"cal-a.example.test", "cal-b.example.test", "cal-c.example.test"}
	anchorTestSourceHosts   = []string{"btc-a.example.test", "btc-b.example.test"}
)

// setAnchorTestOptions points the anchor settings at the test hosts.
func setAnchorTestOptions(t *testing.T, rekorLogID string) {
	t.Helper()
	setFingerprintOptions(t, map[string]string{
		"log_rekor_url":          anchorTestRekorURL,
		"log_rekor_log_id":       rekorLogID,
		"log_ots_calendars":      `["https://cal-a.example.test","https://cal-b.example.test","https://cal-c.example.test"]`,
		"log_ots_upgrade_hosts":  `["` + anchorTestUpgradeHost + `"]`,
		"log_btc_header_sources": `["https://btc-a.example.test/api","https://btc-b.example.test/api"]`,
	})
}

// anchorTestRequest is a request the anchor code sent, with what its
// deadline left at the time.
type anchorTestRequest struct {
	Host, Method, Path string
	Header             http.Header
	Body               []byte
	HasDeadline        bool
	Left               time.Duration
}

// anchorTestNet is the network of the anchor tests: Deps.HTTPClient dials
// one TLS test server for every host name, the server's handler dispatches
// on the Host header, and every request is recorded.
type anchorTestNet struct {
	mu       sync.Mutex
	hosts    map[string]http.HandlerFunc
	requests []anchorTestRequest
	taken    int
	next     http.RoundTripper
}

// useAnchorTestNet installs an anchorTestNet as Deps.HTTPClient, restored
// after the test.
func useAnchorTestNet(t *testing.T) *anchorTestNet {
	t.Helper()
	n := &anchorTestNet{hosts: map[string]http.HandlerFunc{}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		handler := n.hosts[r.Host]
		n.mu.Unlock()
		if handler == nil {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, server.Listener.Addr().String())
		},
		// The test server's certificate names example.com.
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"},
	}
	t.Cleanup(transport.CloseIdleConnections)
	n.next = transport
	previous := configuredDeps.Load()
	var d Deps
	if previous != nil {
		d = *previous
	}
	d.HTTPClient = &http.Client{Transport: n}
	Configure(d)
	t.Cleanup(func() { configuredDeps.Store(previous) })
	return n
}

func (n *anchorTestNet) handle(host string, handler http.HandlerFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hosts[host] = handler
}

func (n *anchorTestNet) RoundTrip(r *http.Request) (*http.Response, error) {
	record := anchorTestRequest{Host: r.URL.Host, Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone()}
	if deadline, ok := r.Context().Deadline(); ok {
		record.HasDeadline, record.Left = true, time.Until(deadline)
	}
	if r.Body != nil {
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		record.Body = body
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	n.mu.Lock()
	n.requests = append(n.requests, record)
	n.mu.Unlock()
	return n.next.RoundTrip(r)
}

// take returns the requests sent since the last take.
func (n *anchorTestNet) take() []anchorTestRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	requests := slices.Clone(n.requests[n.taken:])
	n.taken = len(n.requests)
	return requests
}

// all returns every request sent.
func (n *anchorTestNet) all() []anchorTestRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.requests)
}

// describeAnchorRequests returns "<method> <host><path>" of each request.
func describeAnchorRequests(requests []anchorTestRequest) []string {
	described := make([]string, len(requests))
	for i, r := range requests {
		described[i] = r.Method + " " + r.Host + r.Path
	}
	return described
}

// requireAnchorDeadlines checks that every request carried a deadline of
// at most 30 seconds.
func requireAnchorDeadlines(t *testing.T, requests []anchorTestRequest) {
	t.Helper()
	require.NotEmpty(t, requests)
	for _, r := range requests {
		require.True(t, r.HasDeadline, "%s %s%s has no deadline", r.Method, r.Host, r.Path)
		assert.True(t, r.Left > 0 && r.Left <= 30*time.Second, "%s %s%s has %s left", r.Method, r.Host, r.Path, r.Left)
	}
}

// fakeRekor is a Rekor instance for the anchor tests: its own ECDSA key,
// an in-memory Merkle tree of entries, signed checkpoints and signed entry
// timestamps. mode makes it misbehave: an HTTP status answers every
// submission with that status; "close" drops the connection; "lost" stores
// the entry but answers 503; "tamper" returns another body; "bad_set"
// signs the entry timestamp over another time; "offhost_409" answers 409
// with a Location on another host; "redirect" answers 307 to another host.
type fakeRekor struct {
	t      *testing.T
	key    *ecdsa.PrivateKey
	der    []byte
	logID  string
	mu     sync.Mutex
	mode   string
	hashes []tlog.Hash
	bodies [][]byte
	times  []int64
	posts  [][]byte
	reply  []byte
}

// newFakeRekor serves a fake Rekor at rekor.example.test. Its log already
// holds five entries of others, so inclusion proofs have siblings.
func newFakeRekor(t *testing.T, n *anchorTestNet) *fakeRekor {
	t.Helper()
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), bytes.Repeat([]byte{0x5a}, 32))
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	sum := sha256.Sum256(der)
	r := &fakeRekor{t: t, key: key, der: der, logID: hex.EncodeToString(sum[:])}
	for i := range 5 {
		r.add([]byte(fmt.Sprintf(`{"other":%d}`, i)), logTestNow-3600)
	}
	n.handle(anchorTestRekorHost, r.serve)
	return r
}

func (r *fakeRekor) setMode(mode string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = mode
}

// takePosts returns the submitted bodies since the last call.
func (r *fakeRekor) takePosts() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	posts := r.posts
	r.posts = nil
	return posts
}

func (r *fakeRekor) lastReply() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reply
}

// count reports how many entries hold body.
func (r *fakeRekor) count(body []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, b := range r.bodies {
		if bytes.Equal(b, body) {
			count++
		}
	}
	return count
}

func (r *fakeRekor) reader() tlog.HashReader {
	return tlog.HashReaderFunc(func(indexes []int64) ([]tlog.Hash, error) {
		hashes := make([]tlog.Hash, len(indexes))
		for i, index := range indexes {
			hashes[i] = r.hashes[index]
		}
		return hashes, nil
	})
}

// add appends an entry integrated at time at and returns its shard index.
// The caller holds r.mu, or the fake is not serving yet.
func (r *fakeRekor) add(body []byte, at int64) int64 {
	index := int64(len(r.bodies))
	hashes, err := tlog.StoredHashes(index, body, r.reader())
	assert.NoError(r.t, err)
	r.hashes = append(r.hashes, hashes...)
	r.bodies = append(r.bodies, slices.Clone(body))
	r.times = append(r.times, at)
	return index
}

func (r *fakeRekor) uuid(index int64) string {
	leaf := tlog.RecordHash(r.bodies[index])
	return fakeRekorTreeID + hex.EncodeToString(leaf[:])
}

// fakeRekorNoteSigner signs checkpoints as Rekor does: ECDSA P-256 over
// SHA-256 of the note text, key hash from SHA-256 of the PKIX DER.
type fakeRekorNoteSigner struct {
	key *ecdsa.PrivateKey
}

func (s fakeRekorNoteSigner) Name() string { return anchorTestRekorHost }

func (s fakeRekorNoteSigner) KeyHash() uint32 {
	der, _ := x509.MarshalPKIXPublicKey(&s.key.PublicKey)
	sum := sha256.Sum256(der)
	return binary.BigEndian.Uint32(sum[:4])
}

func (s fakeRekorNoteSigner) Sign(msg []byte) ([]byte, error) {
	sum := sha256.Sum256(msg)
	return ecdsa.SignASN1(cryptorand.Reader, s.key, sum[:])
}

// fakeRekorCheckpoint is a Rekor checkpoint of a tree, signed with key.
func fakeRekorCheckpoint(key *ecdsa.PrivateKey, size int64, root tlog.Hash) (string, error) {
	text := fmt.Sprintf("%s - %s\n%d\n%s\n", anchorTestRekorHost, fakeRekorTreeDecimal, size, base64.StdEncoding.EncodeToString(root[:]))
	signed, err := note.Sign(&note.Note{Text: text}, fakeRekorNoteSigner{key: key})
	return string(signed), err
}

// entryReply is the reply {uuid: entry} of the entry at index, with its
// inclusion proof in the current tree. The caller holds r.mu.
func (r *fakeRekor) entryReply(index int64) []byte {
	size := int64(len(r.bodies))
	root, err := tlog.TreeHash(size, r.reader())
	assert.NoError(r.t, err)
	proof, err := tlog.ProveRecord(size, index, r.reader())
	assert.NoError(r.t, err)
	hashes := make([]string, len(proof))
	for i, h := range proof {
		hashes[i] = hex.EncodeToString(h[:])
	}
	body := r.bodies[index]
	if r.mode == "tamper" {
		body = bytes.Replace(body, []byte(`"algorithm":"sha256"`), []byte(`"algorithm":"sha512"`), 1)
	}
	bodyB64 := base64.StdEncoding.EncodeToString(body)
	logIndex := fakeRekorIndexOffset + index
	signedTime := r.times[index]
	if r.mode == "bad_set" {
		signedTime++
	}
	payload, err := CanonicalJSON(rekorSETPayload{Body: bodyB64, IntegratedTime: signedTime, LogID: r.logID, LogIndex: logIndex})
	assert.NoError(r.t, err)
	payloadHash := sha256.Sum256(payload)
	set, err := ecdsa.SignASN1(cryptorand.Reader, r.key, payloadHash[:])
	assert.NoError(r.t, err)
	checkpoint, err := fakeRekorCheckpoint(r.key, size, root)
	assert.NoError(r.t, err)
	reply, err := common.Marshal(map[string]rekorEntry{r.uuid(index): {
		Body: bodyB64, IntegratedTime: r.times[index], LogID: r.logID, LogIndex: logIndex,
		Verification: &rekorVerification{
			SignedEntryTimestamp: base64.StdEncoding.EncodeToString(set),
			InclusionProof: &rekorInclusionProof{
				Checkpoint: checkpoint, Hashes: hashes, LogIndex: index, RootHash: hex.EncodeToString(root[:]), TreeSize: size,
			},
		},
	}})
	assert.NoError(r.t, err)
	r.reply = reply
	return reply
}

func (r *fakeRekor) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	const entries = "/api/v1/log/entries"
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/api/v1/log/publicKey":
		_, _ = w.Write(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: r.der}))
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, entries+"/"):
		for i := range r.bodies {
			if r.uuid(int64(i)) == strings.TrimPrefix(req.URL.Path, entries+"/") {
				_, _ = w.Write(r.entryReply(int64(i)))
				return
			}
		}
		http.NotFound(w, req)
	case req.Method == http.MethodPost && req.URL.Path == entries:
		body, err := io.ReadAll(req.Body)
		assert.NoError(r.t, err)
		r.posts = append(r.posts, body)
		if status, err := strconv.Atoi(r.mode); err == nil {
			w.WriteHeader(status)
			return
		}
		switch r.mode {
		case "close":
			conn, _, err := w.(http.Hijacker).Hijack()
			if assert.NoError(r.t, err) {
				_ = conn.Close()
			}
			return
		case "offhost_409":
			w.Header().Set("Location", "https://"+anchorTestEvilHost+entries+"/"+strings.Repeat("0", 80))
			w.WriteHeader(http.StatusConflict)
			return
		case "redirect":
			http.Redirect(w, req, "https://"+anchorTestEvilHost+entries, http.StatusTemporaryRedirect)
			return
		}
		if index := slices.IndexFunc(r.bodies, func(b []byte) bool { return bytes.Equal(b, body) }); index >= 0 {
			w.Header().Set("Location", entries+"/"+r.uuid(int64(index)))
			w.WriteHeader(http.StatusConflict)
			return
		}
		index := r.add(body, CurrentDeps().Now().Unix())
		if r.mode == "lost" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(r.entryReply(index))
	default:
		http.NotFound(w, req)
	}
}

// fakeOTS is the OpenTimestamps calendars cal-a, cal-b and cal-c, the
// upgrade host and the Bitcoin header sources btc-a and btc-b of the anchor
// tests. A calendar answers a digest with fakeCalendarStamp and a pending
// attestation naming pending[host]. An upgrade host in upgrade answers a
// commitment with a Bitcoin attestation of a new block whose header both
// sources serve ("agree"), or btc-b serves another header ("disagree"), or
// redirects to evil.example.test ("redirect"); otherwise it answers 404. An
// upgrade, once made, is answered again.
type fakeOTS struct {
	mu       sync.Mutex
	refuse   map[string]bool
	pending  map[string]string
	upgrade  map[string]string
	upgrades map[string][]byte
	heights  map[string]uint64
	headers  map[string]map[uint64][]byte
	down     map[string]bool
	height   uint64
}

func newFakeOTS(n *anchorTestNet) *fakeOTS {
	o := &fakeOTS{
		refuse: map[string]bool{}, pending: map[string]string{}, upgrade: map[string]string{}, upgrades: map[string][]byte{},
		heights: map[string]uint64{}, headers: map[string]map[uint64][]byte{}, down: map[string]bool{}, height: 800_000,
	}
	for _, host := range anchorTestCalendarHosts {
		o.pending[host] = "https://" + host
		n.handle(host, o.serveCalendar)
	}
	n.handle(anchorTestUpgradeHost, o.serveCalendar)
	for _, host := range anchorTestSourceHosts {
		o.headers[host] = map[uint64][]byte{}
		n.handle(host, o.serveSource)
	}
	return o
}

// set changes the fake under its lock.
func (o *fakeOTS) set(change func(o *fakeOTS)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	change(o)
}

// heightOf returns the block height of the upgrade host made for a
// commitment.
func (o *fakeOTS) heightOf(host string, commitment []byte) uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.heights[host+"/"+hex.EncodeToString(commitment)]
}

func (o *fakeOTS) serveCalendar(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/digest":
		digest, err := io.ReadAll(r.Body)
		if o.refuse[r.Host] || err != nil || len(digest) != sha256.Size {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(fakeCalendarStamp(digest, r.Host, o.pending[r.Host]).bytes())
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/timestamp/"):
		commitmentHex := strings.TrimPrefix(r.URL.Path, "/timestamp/")
		key := r.Host + "/" + commitmentHex
		if reply, ok := o.upgrades[key]; ok {
			_, _ = w.Write(reply)
			return
		}
		commitment, err := hex.DecodeString(commitmentHex)
		mode := o.upgrade[r.Host]
		if mode == "" || err != nil {
			http.NotFound(w, r)
			return
		}
		if mode == "redirect" {
			http.Redirect(w, r, "https://"+anchorTestEvilHost+r.URL.Path, http.StatusFound)
			return
		}
		height := o.height
		o.height++
		stamp, merkleRoot := fakeBitcoinUpgrade(commitment, []byte("block of "+r.Host), height)
		blockTime := uint32(CurrentDeps().Now().Unix() - 600)
		header := mineTestBTCHeader(merkleRoot, blockTime, false)
		o.headers["btc-a.example.test"][height] = header
		o.headers["btc-b.example.test"][height] = header
		if mode == "disagree" {
			o.headers["btc-b.example.test"][height] = mineTestBTCHeader(merkleRoot, blockTime+1, false)
		}
		o.upgrades[key], o.heights[key] = stamp.bytes(), height
		_, _ = w.Write(o.upgrades[key])
	default:
		http.NotFound(w, r)
	}
}

// serveSource is an Esplora header source: block-height/<h> gives the
// block hash, block/<hash>/header the header in hex.
func (o *fakeOTS) serveSource(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.down[r.Host] {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	headers := o.headers[r.Host]
	if heightText, ok := strings.CutPrefix(r.URL.Path, "/api/block-height/"); ok {
		height, err := strconv.ParseUint(heightText, 10, 64)
		if header, found := headers[height]; err == nil && found {
			parsed, _ := parseBTCHeader(header)
			_, _ = io.WriteString(w, parsed.Hash)
			return
		}
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/block/"); ok {
		if hash, ok := strings.CutSuffix(rest, "/header"); ok {
			for _, header := range headers {
				if parsed, _ := parseBTCHeader(header); parsed.Hash == hash {
					_, _ = io.WriteString(w, hex.EncodeToString(header))
					return
				}
			}
		}
	}
	http.NotFound(w, r)
}

// fakeOTSNonce is the nonce a test calendar appends to a digest.
func fakeOTSNonce(host string) []byte {
	sum := sha256.Sum256([]byte("nonce of " + host))
	return sum[:16]
}

// fakeOTSCommitment is the commitment a test calendar promises to anchor:
// SHA-256 of the digest and its nonce.
func fakeOTSCommitment(digest []byte, host string) []byte {
	sum := sha256.Sum256(slices.Concat(digest, fakeOTSNonce(host)))
	return sum[:]
}

func testPendingAttestation(uri string) otsAttestation {
	var payload bytes.Buffer
	putOTSVarbytes(&payload, []byte(uri))
	return otsAttestation{Tag: otsAttPending, Payload: payload.Bytes(), URI: uri}
}

func testBitcoinAttestation(height uint64) otsAttestation {
	var payload bytes.Buffer
	putOTSVaruint(&payload, height)
	return otsAttestation{Tag: otsAttBitcoin, Payload: payload.Bytes(), Height: height}
}

// fakeCalendarStamp is a test calendar's answer to a digest: append the
// calendar's nonce, SHA-256, and a pending attestation naming uri.
func fakeCalendarStamp(digest []byte, host, uri string) *otsStamp {
	nonce := fakeOTSNonce(host)
	commitment := &otsStamp{Msg: fakeOTSCommitment(digest, host), Attestations: []otsAttestation{testPendingAttestation(uri)}}
	appended := &otsStamp{Msg: slices.Concat(digest, nonce), Edges: []otsEdge{{Op: otsOp{Tag: otsOpSHA256}, Next: commitment}}}
	return &otsStamp{Msg: slices.Clone(digest), Edges: []otsEdge{{Op: otsOp{Tag: otsOpAppend, Arg: nonce}, Next: appended}}}
}

// fakeBitcoinUpgrade is an upgrade of a commitment: prepend prefix,
// SHA-256, and a Bitcoin attestation of height. It also returns the
// attested message, the block's merkle root.
func fakeBitcoinUpgrade(commitment, prefix []byte, height uint64) (*otsStamp, []byte) {
	sum := sha256.Sum256(slices.Concat(prefix, commitment))
	attested := &otsStamp{Msg: sum[:], Attestations: []otsAttestation{testBitcoinAttestation(height)}}
	prepended := &otsStamp{Msg: slices.Concat(prefix, commitment), Edges: []otsEdge{{Op: otsOp{Tag: otsOpSHA256}, Next: attested}}}
	return &otsStamp{Msg: slices.Clone(commitment), Edges: []otsEdge{{Op: otsOp{Tag: otsOpPrepend, Arg: prefix}, Next: prepended}}}, sum[:]
}

// mineTestBTCHeader returns a block header committing to merkleRoot that
// claims the easiest regtest target (bits 0x207fffff), with the first nonce
// whose hash meets that target, or with miss the first whose hash does not.
func mineTestBTCHeader(merkleRoot []byte, blockTime uint32, miss bool) []byte {
	header := make([]byte, btcHeaderSize)
	binary.LittleEndian.PutUint32(header[0:4], 0x20000000)
	copy(header[36:68], merkleRoot)
	binary.LittleEndian.PutUint32(header[68:72], blockTime)
	binary.LittleEndian.PutUint32(header[72:76], 0x207fffff)
	target, _ := btcCompactTarget(0x207fffff)
	for nonce := uint32(0); ; nonce++ {
		binary.LittleEndian.PutUint32(header[76:80], nonce)
		parsed, _ := parseBTCHeader(header)
		hash, _ := new(big.Int).SetString(parsed.Hash, 16)
		if (hash.Cmp(target) <= 0) != miss {
			return header
		}
	}
}

// useEasyBitcoinTargets lets headers claim the easiest regtest target, so
// the tests mine them in a few hashes; the default floor is restored after
// the test.
func useEasyBitcoinTargets(t *testing.T) {
	t.Helper()
	previous := btcMaxTarget
	btcMaxTarget, _ = btcCompactTarget(0x207fffff)
	t.Cleanup(func() { btcMaxTarget = previous })
}

// signTestCheckpoint appends an annotation and signs a checkpoint of the
// grown tree.
func signTestCheckpoint(t *testing.T, text string) *model.FpCheckpoint {
	t.Helper()
	appendTestAnnotation(t, text)
	result, err := SignCheckpoint(context.Background())
	require.NoError(t, err)
	require.True(t, result.Created)
	cp, err := model.GetFpCheckpoint(result.TreeSize)
	require.NoError(t, err)
	return cp
}

// anchorRow returns the anchor of kind of the checkpoint of tree size
// size, or nil.
func anchorRow(t *testing.T, size int64, kind string) *model.FpAnchor {
	t.Helper()
	rows, err := model.ListFpAnchors(0, size, 0)
	require.NoError(t, err)
	for _, row := range rows {
		if row.Kind == kind {
			return &row
		}
	}
	return nil
}

// noticesOfKind keeps the recorded notices of kind.
func noticesOfKind(notices []string, kind string) []string {
	var kept []string
	for _, notice := range notices {
		if strings.HasPrefix(notice, kind+"/") {
			kept = append(kept, notice)
		}
	}
	return kept
}

// TestAnchorRekor anchors checkpoints in a fake Rekor. Submission: the
// prepared body is the exact canonical hashedrekord, signed with the anchor
// key and never signed again; 201 and 409 (with the entry read from the
// Location) confirm the anchor with a receipt that verifies offline and
// fails for every altered part; transport errors, 429 and 5xx back off
// min(2^attempts, 24) hours with the same bytes; other statuses (a redirect
// included, which is not followed) and entries that do not verify fail with
// rekor_failed; every request has a 30 second deadline; no key text reaches
// the server log. Task: the hourly run with its due logic, the anchor key
// missing or not listed, Rekor down, a refusing calendar, the anchor
// entries and the notices, and the status view. Late confirmation: a set
// whose Rekor anchor is confirmed after newer sets began, or whose entry
// could not be appended at first, still gets its one anchor entry.
func TestAnchorRekor(t *testing.T) {
	t.Run("submission", func(t *testing.T) {
		useTestDatabase(t)
		f := useTestLog(t)
		serverLog := captureServerLog(t)
		ctx := context.Background()
		anchorNet := useAnchorTestNet(t)
		rekor := newFakeRekor(t, anchorNet)
		setAnchorTestOptions(t, rekor.logID)
		_, err := InitLog(ctx)
		require.NoError(t, err)
		signer, err := LoadAnchorSigner()
		require.NoError(t, err)
		_, keys, err := latestLogKeys(model.DB, 0)
		require.NoError(t, err)

		// The prepared body is the canonical hashedrekord of the signed
		// checkpoint's SHA-256, signed with the anchor key; preparing
		// again (a crash before the send) returns the stored bytes.
		cp, err := model.GetFpCheckpoint(1)
		require.NoError(t, err)
		digest := sha256.Sum256([]byte(cp.SignedNote))
		a, err := PrepareRekorAnchor(cp, signer, anchorTestRekorURL)
		require.NoError(t, err)
		var prepared rekorHashedRekord
		require.NoError(t, common.UnmarshalJsonStr(string(a.RequestBody), &prepared))
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: signer.PublicDER})
		assert.Equal(t, `{"apiVersion":"0.0.1","kind":"hashedrekord","spec":{"data":{"hash":{"algorithm":"sha256","value":"`+
			hex.EncodeToString(digest[:])+`"}},"signature":{"content":"`+prepared.Spec.Signature.Content+
			`","publicKey":{"content":"`+base64.StdEncoding.EncodeToString(publicPEM)+`"}}}}`, string(a.RequestBody))
		signature, err := base64.StdEncoding.DecodeString(prepared.Spec.Signature.Content)
		require.NoError(t, err)
		assert.True(t, ecdsa.VerifyASN1(&signer.Key.PublicKey, digest[:], signature), "the body is signed with the anchor key")
		assert.Equal(t, [6]any{model.FpAnchorStatusPrepared, hex.EncodeToString(digest[:]), int64(-1), logTestNow, 0, anchorTestRekorURL},
			[6]any{a.Status, a.Digest, a.ExternalIndex, a.NextAttemptAt, a.Attempts, a.Target})
		again, err := PrepareRekorAnchor(cp, signer, anchorTestRekorURL)
		require.NoError(t, err)
		assert.Equal(t, [2]any{a.Id, a.RequestBody}, [2]any{again.Id, again.RequestBody}, "a second prepare signs nothing new")
		assert.Empty(t, anchorNet.take(), "preparing sends nothing")

		// 201: the entry is verified and the anchor confirmed at its
		// integrated time, with a receipt that verifies offline.
		require.NoError(t, SubmitRekorAnchor(ctx, a))
		requests := anchorNet.take()
		require.Equal(t, []string{"GET rekor.example.test/api/v1/log/publicKey", "POST rekor.example.test/api/v1/log/entries"}, describeAnchorRequests(requests))
		assert.Equal(t, string(a.RequestBody), string(requests[1].Body))
		assert.Equal(t, "application/json", requests[1].Header.Get("Content-Type"))
		leaf := tlog.RecordHash([]byte(a.RequestBody))
		uuid := fakeRekorTreeID + hex.EncodeToString(leaf[:])
		stored, err := model.GetFpAnchor(a.Id)
		require.NoError(t, err)
		assert.Equal(t, [6]any{model.FpAnchorStatusConfirmed, logTestNow, uuid, fakeRekorIndexOffset + 5, 0, ""},
			[6]any{stored.Status, stored.ConfirmedAt, stored.ExternalID, stored.ExternalIndex, stored.Attempts, stored.LastError})
		assert.Equal(t, [3]any{stored.Status, stored.ExternalID, stored.Receipt}, [3]any{a.Status, a.ExternalID, a.Receipt}, "the caller's anchor is updated too")
		var receipt RekorReceipt
		require.NoError(t, common.UnmarshalJsonStr(string(stored.Receipt), &receipt))
		assert.Equal(t, [7]any{uuid, fakeRekorIndexOffset + 5, int64(5), fakeRekorTreeID, logTestNow, rekor.logID, int64(6)},
			[7]any{receipt.UUID, receipt.LogIndex, receipt.ShardLogIndex, receipt.TreeID, receipt.IntegratedTime, receipt.LogID, receipt.Inclusion.TreeSize})
		body, err := base64.StdEncoding.DecodeString(receipt.BodyB64)
		require.NoError(t, err)
		assert.Equal(t, string(a.RequestBody), string(body))
		raw, err := base64.StdEncoding.DecodeString(receipt.RawResponseB64)
		require.NoError(t, err)
		assert.Equal(t, string(rekor.lastReply()), string(raw), "the reply is kept verbatim")
		assert.Equal(t, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: rekor.der})), receipt.RekorPublicKeyPEM)
		require.NoError(t, VerifyRekorReceipt(receipt, digest, keys.AnchorKeys, rekor.logID))

		// Every altered part of the receipt fails the offline check.
		otherKey, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), bytes.Repeat([]byte{0x77}, 32))
		require.NoError(t, err)
		otherDER, err := x509.MarshalPKIXPublicKey(&otherKey.PublicKey)
		require.NoError(t, err)
		otherSum := sha256.Sum256(otherDER)
		otherAnchorKey := AnchorKey{Algorithm: AnchorKeyAlgorithm, PublicKeyDER: base64.StdEncoding.EncodeToString(otherDER), KeyID: hex.EncodeToString(otherSum[:])}
		root, err := parseLogHash(receipt.Inclusion.RootHash)
		require.NoError(t, err)
		biggerTree, err := fakeRekorCheckpoint(rekor.key, receipt.Inclusion.TreeSize+1, root)
		require.NoError(t, err)
		otherSigner, err := fakeRekorCheckpoint(otherKey, receipt.Inclusion.TreeSize, root)
		require.NoError(t, err)
		otherDigest := base64.StdEncoding.EncodeToString(bytes.Replace(body, []byte(hex.EncodeToString(digest[:])), []byte(strings.Repeat("0", 64)), 1))
		tampered := []struct {
			name   string
			change func(r *RekorReceipt)
			keys   []AnchorKey
			logID  string
			want   string
		}{
			{name: "another pinned log", logID: strings.Repeat("ab", 32), want: "does not match log_rekor_log_id"},
			{name: "the Rekor key of another log", change: func(r *RekorReceipt) {
				r.RekorPublicKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: otherDER}))
			}, want: "does not match log_rekor_log_id"},
			{name: "an entry of another log", change: func(r *RekorReceipt) { r.LogID = hex.EncodeToString(otherSum[:]) }, want: "from another log"},
			{name: "an anchor key the log does not list", keys: []AnchorKey{otherAnchorKey}, want: "does not list at this checkpoint"},
			{name: "a body of another digest", change: func(r *RekorReceipt) { r.BodyB64 = otherDigest }, want: "not a hashedrekord of the checkpoint digest"},
			{name: "the uuid of another entry", change: func(r *RekorReceipt) { r.UUID = fakeRekorTreeID + strings.Repeat("0", 64) }, want: "uuid does not name the entry body"},
			{name: "an altered proof hash", change: func(r *RekorReceipt) { r.Inclusion.Hashes[0] = strings.Repeat("00", 32) }, want: "inclusion proof does not verify"},
			{name: "a proof of another index", change: func(r *RekorReceipt) { r.Inclusion.LogIndex-- }, want: "inclusion proof does not verify"},
			{name: "a checkpoint of another tree", change: func(r *RekorReceipt) { r.Inclusion.Checkpoint = biggerTree }, want: "does not state the inclusion proof's tree"},
			{name: "a checkpoint signed by another key", change: func(r *RekorReceipt) { r.Inclusion.Checkpoint = otherSigner }, want: "checkpoint signature does not verify"},
			{name: "another integrated time", change: func(r *RekorReceipt) { r.IntegratedTime++ }, want: "signed entry timestamp does not verify"},
			{name: "another global index", change: func(r *RekorReceipt) { r.LogIndex++ }, want: "signed entry timestamp does not verify"},
		}
		for _, c := range tampered {
			r := receipt
			r.Inclusion.Hashes = slices.Clone(receipt.Inclusion.Hashes)
			if c.change != nil {
				c.change(&r)
			}
			anchorKeys, logID := keys.AnchorKeys, rekor.logID
			if c.keys != nil {
				anchorKeys = c.keys
			}
			if c.logID != "" {
				logID = c.logID
			}
			assert.ErrorContains(t, VerifyRekorReceipt(r, digest, anchorKeys, logID), c.want, c.name)
		}

		// Transport errors, 429 and 5xx back off min(2^attempts, 24) hours
		// and resend the stored bytes.
		cp2 := signTestCheckpoint(t, "backoff")
		a2, err := PrepareRekorAnchor(cp2, signer, anchorTestRekorURL)
		require.NoError(t, err)
		backoff := []struct {
			mode, class string
			hours       int64
		}{
			{"503", "http_503", 2}, {"429", "http_429", 4}, {"close", "transport", 8},
			{"500", "http_500", 16}, {"503", "http_503", 24}, {"502", "http_502", 24},
		}
		for i, b := range backoff {
			rekor.setMode(b.mode)
			f.now.Add(3600)
			require.NoError(t, SubmitRekorAnchor(ctx, a2), b.mode)
			stored, err := model.GetFpAnchor(a2.Id)
			require.NoError(t, err)
			assert.Equal(t, [4]any{model.FpAnchorStatusPrepared, i + 1, f.now.Load() + b.hours*3600, b.class},
				[4]any{stored.Status, stored.Attempts, stored.NextAttemptAt, stored.LastError}, "attempt %d (%s)", i+1, b.mode)
		}
		assert.Empty(t, f.takeNotices(), "a retried anchor tells nobody")

		// A reply lost after Rekor stored the entry: the resend gets 409,
		// and the entry is read from the Location on the same host.
		rekor.setMode("lost")
		f.now.Add(3600)
		lostAt := f.now.Load()
		require.NoError(t, SubmitRekorAnchor(ctx, a2))
		assert.Equal(t, [2]any{model.FpAnchorStatusPrepared, 7}, [2]any{a2.Status, a2.Attempts})
		rekor.setMode("")
		f.now.Add(3600)
		anchorNet.take()
		require.NoError(t, SubmitRekorAnchor(ctx, a2))
		leaf2 := tlog.RecordHash([]byte(a2.RequestBody))
		uuid2 := fakeRekorTreeID + hex.EncodeToString(leaf2[:])
		assert.Equal(t, []string{"GET rekor.example.test/api/v1/log/publicKey", "POST rekor.example.test/api/v1/log/entries",
			"GET rekor.example.test/api/v1/log/entries/" + uuid2}, describeAnchorRequests(anchorNet.take()))
		stored, err = model.GetFpAnchor(a2.Id)
		require.NoError(t, err)
		assert.Equal(t, [4]any{model.FpAnchorStatusConfirmed, lostAt, uuid2, ""}, [4]any{stored.Status, stored.ConfirmedAt, stored.ExternalID, stored.LastError})
		posts := rekor.takePosts()
		require.Len(t, posts, len(backoff)+3)
		for _, post := range posts[1:] {
			assert.Equal(t, string(a2.RequestBody), string(post), "every resend is byte-identical")
		}
		assert.Equal(t, 1, rekor.count([]byte(a2.RequestBody)), "Rekor holds the anchor once")

		// Other statuses and entries that do not verify fail for good and
		// tell root.
		failures := []struct {
			name, mode, class, logID string
		}{
			{name: "a client error", mode: "400", class: "http_400"},
			{name: "an entry body that differs", mode: "tamper", class: "verification_failed"},
			{name: "a signed entry timestamp that does not verify", mode: "bad_set", class: "verification_failed"},
			{name: "a conflict located on another host", mode: "offhost_409", class: "http_409"},
			{name: "a redirect to another host", mode: "redirect", class: "http_307"},
			{name: "a Rekor key that is not the pinned log", class: "log_key_mismatch", logID: strings.Repeat("cd", 32)},
		}
		for _, c := range failures {
			cp := signTestCheckpoint(t, c.name)
			a, err := PrepareRekorAnchor(cp, signer, anchorTestRekorURL)
			require.NoError(t, err)
			rekor.setMode(c.mode)
			if c.logID != "" {
				setFingerprintOptions(t, map[string]string{"log_rekor_log_id": c.logID})
			}
			require.NoError(t, SubmitRekorAnchor(ctx, a), c.name)
			setFingerprintOptions(t, map[string]string{"log_rekor_log_id": rekor.logID})
			stored, err := model.GetFpAnchor(a.Id)
			require.NoError(t, err)
			class, _, _ := strings.Cut(stored.LastError, ":")
			assert.Equal(t, [2]any{model.FpAnchorStatusFailed, c.class}, [2]any{stored.Status, class}, c.name)
			assert.Equal(t, []string{fmt.Sprintf("rekor_failed/anchor:%d/map[Class:%s Id:%d Size:%d]", a.Id, c.class, a.Id, cp.TreeSize)}, f.takeNotices(), c.name)
			anchorNet.take()
			require.Error(t, SubmitRekorAnchor(ctx, stored), "a failed anchor is not sent again")
			assert.Empty(t, anchorNet.take(), c.name)
		}
		rekor.setMode("")

		// Every request had a 30 second deadline and went to Rekor (no
		// redirect or foreign Location was followed), and no key text
		// reached the server log, a request or a stored row.
		requireAnchorDeadlines(t, anchorNet.all())
		for _, r := range anchorNet.all() {
			assert.Equal(t, anchorTestRekorHost, r.Host, "%s %s%s", r.Method, r.Host, r.Path)
		}
		anchorSecret := strings.Split(f.anchor, "\n")[1]
		assert.NotContains(t, serverLog.String(), anchorSecret)
		for _, r := range anchorNet.all() {
			assert.NotContains(t, string(r.Body), anchorSecret)
		}
		var rows []model.FpAnchor
		require.NoError(t, model.DB.Find(&rows).Error)
		for _, row := range rows {
			assert.NotContains(t, string(row.Receipt)+string(row.RequestBody)+row.LastError, anchorSecret)
		}
	})

	t.Run("task", func(t *testing.T) {
		useTestDatabase(t)
		f := useTestLog(t)
		ctx := context.Background()
		anchorNet := useAnchorTestNet(t)
		rekor := newFakeRekor(t, anchorNet)
		ots := newFakeOTS(anchorNet)
		useEasyBitcoinTargets(t)
		setAnchorTestOptions(t, rekor.logID)
		ots.set(func(o *fakeOTS) {
			for _, host := range anchorTestCalendarHosts {
				o.upgrade[host] = "agree"
			}
		})
		_, err := InitLog(ctx)
		require.NoError(t, err)
		start := f.now.Load()
		hour := func(h int64) int64 { return start + h*3600 }
		runAt := func(h int64) (AnchorSummary, error) {
			f.now.Store(hour(h))
			return RunAnchorTask(ctx)
		}
		run := func(h int64) AnchorSummary {
			t.Helper()
			summary, err := runAt(h)
			require.NoError(t, err, "hour %d", h)
			return summary
		}
		anchorEntries := func() []model.FpLogEntry {
			t.Helper()
			entries, err := model.ListFpLogEntries(model.FpLogEntryFilter{Type: string(LogEntryAnchor)}, 0, 0)
			require.NoError(t, err)
			return entries
		}
		calendarRefs := func(at int64, hosts ...string) []OTSAnchorRef {
			refs := make([]OTSAnchorRef, len(hosts))
			for i, host := range hosts {
				refs[i] = OTSAnchorRef{Calendar: "https://" + host, SubmittedAt: at}
			}
			return refs
		}

		// Hour 0: the first set anchors checkpoint 1 in Rekor and at every
		// calendar, and the anchor entry is appended once.
		assert.Equal(t, AnchorSummary{Rekor: 1, OTSSubmitted: 3, AnchorEntries: 1}, run(0))
		assert.Empty(t, f.takeNotices())
		rekor1 := anchorRow(t, 1, model.FpAnchorKindRekor)
		require.NotNil(t, rekor1)
		assert.Equal(t, [2]any{model.FpAnchorStatusConfirmed, fakeRekorIndexOffset + 5}, [2]any{rekor1.Status, rekor1.ExternalIndex})
		entries := anchorEntries()
		require.Len(t, entries, 1)
		assert.Equal(t, "checkpoint:1", entries[0].Subject)
		assert.Equal(t, AnchorBody{CheckpointSize: 1, CheckpointSHA256: rekor1.Digest,
			Rekor: &RekorAnchorRef{URL: anchorTestRekorURL, UUID: rekor1.ExternalID, LogIndex: rekor1.ExternalIndex, IntegratedTime: start},
			OTS:   calendarRefs(start, anchorTestCalendarHosts...)}, logEntryBody[AnchorBody](t, entries[0]))
		rows, err := model.ListFpAnchors(0, 1, 0)
		require.NoError(t, err)
		require.Len(t, rows, 4)
		for _, row := range rows[1:] {
			assert.Equal(t, [3]any{model.FpAnchorKindOTS, model.FpAnchorStatusPending, hour(6)}, [3]any{row.Kind, row.Status, row.NextAttemptAt}, row.Target)
		}
		requireLogConsistent(t)
		assert.Equal(t, AnchorSummary{}, run(0), "a second run has nothing to do")
		assert.Len(t, anchorEntries(), 1)

		// A newer checkpoint is not anchored before 23 hours; at hour 6
		// the proofs are confirmed.
		cp2 := signTestCheckpoint(t, "second")
		assert.Equal(t, AnchorSummary{}, run(1))
		assert.Equal(t, AnchorSummary{OTSConfirmed: 3}, run(6))
		assert.Nil(t, anchorRow(t, cp2.TreeSize, model.FpAnchorKindOTS))

		// Hour 23 without an anchor key: Rekor is skipped and root is
		// told; OpenTimestamps runs on. Hour 24 with a key the log does
		// not list: still no Rekor anchor. Hour 25 with the listed key:
		// the set is completed and logged.
		t.Setenv(EnvAnchorKey, "")
		assert.Equal(t, AnchorSummary{OTSSubmitted: 3}, run(23))
		assert.Equal(t, []string{"anchor_key_missing/log/map[]"}, f.takeNotices())
		t.Setenv(EnvAnchorKey, newAnchorTestKey(t, 0x22))
		assert.Equal(t, AnchorSummary{}, run(24))
		assert.Equal(t, []string{"anchor_key_missing/log/map[]"}, f.takeNotices())
		assert.Nil(t, anchorRow(t, cp2.TreeSize, model.FpAnchorKindRekor))
		t.Setenv(EnvAnchorKey, f.anchor)
		assert.Equal(t, AnchorSummary{Rekor: 1, AnchorEntries: 1}, run(25))
		assert.Empty(t, f.takeNotices())
		entries = anchorEntries()
		require.Len(t, entries, 2)
		assert.Equal(t, calendarRefs(hour(23), anchorTestCalendarHosts...), logEntryBody[AnchorBody](t, entries[1]).OTS)

		// Hour 48, Rekor answers 503: the set waits for its Rekor anchor,
		// whose retry is skipped while the key is missing.
		cp3 := signTestCheckpoint(t, "third")
		rekor.setMode("503")
		assert.Equal(t, AnchorSummary{OTSSubmitted: 3, OTSConfirmed: 3}, run(48))
		rekor3 := anchorRow(t, cp3.TreeSize, model.FpAnchorKindRekor)
		assert.Equal(t, [3]any{model.FpAnchorStatusPrepared, 1, hour(50)}, [3]any{rekor3.Status, rekor3.Attempts, rekor3.NextAttemptAt})
		t.Setenv(EnvAnchorKey, "")
		assert.Equal(t, AnchorSummary{}, run(50))
		assert.Equal(t, []string{"anchor_key_missing/log/map[]"}, f.takeNotices())
		assert.Equal(t, 1, anchorRow(t, cp3.TreeSize, model.FpAnchorKindRekor).Attempts)
		t.Setenv(EnvAnchorKey, f.anchor)
		assert.Equal(t, AnchorSummary{}, run(50))
		rekor3 = anchorRow(t, cp3.TreeSize, model.FpAnchorKindRekor)
		assert.Equal(t, [2]any{2, hour(54)}, [2]any{rekor3.Attempts, rekor3.NextAttemptAt})
		rekor.setMode("")
		assert.Equal(t, AnchorSummary{Rekor: 1, OTSConfirmed: 3, AnchorEntries: 1}, run(54))
		assert.Empty(t, f.takeNotices())
		assert.Len(t, anchorEntries(), 3)

		// Hour 77, cal-c refuses: it is asked again every hour while the
		// set is younger than 24 hours. With two calendars the set is
		// logged only once 24 hours have passed, and root is told.
		cp4 := signTestCheckpoint(t, "fourth")
		rekor.setMode("503")
		ots.set(func(o *fakeOTS) { o.refuse["cal-c.example.test"] = true })
		summary, err := runAt(77)
		require.ErrorContains(t, err, "https://cal-c.example.test")
		assert.Equal(t, AnchorSummary{OTSSubmitted: 2}, summary)
		summary, err = runAt(78)
		require.ErrorContains(t, err, "https://cal-c.example.test")
		assert.Equal(t, AnchorSummary{}, summary)
		rekor.setMode("")
		summary, err = runAt(79)
		require.ErrorContains(t, err, "https://cal-c.example.test")
		assert.Equal(t, AnchorSummary{Rekor: 1}, summary)
		summary, err = runAt(83)
		require.ErrorContains(t, err, "https://cal-c.example.test")
		assert.Equal(t, AnchorSummary{OTSConfirmed: 2}, summary)
		assert.Len(t, anchorEntries(), 3)
		assert.Empty(t, f.takeNotices())
		anchorNet.take()
		assert.Equal(t, AnchorSummary{AnchorEntries: 1}, run(101))
		assert.NotContains(t, describeAnchorRequests(anchorNet.take()), "POST cal-c.example.test/digest", "the window has closed")
		assert.Equal(t, []string{fmt.Sprintf("ots_calendars_short/checkpoint:%d/map[Accepted:2 Size:%d]", cp4.TreeSize, cp4.TreeSize)}, f.takeNotices())
		entries = anchorEntries()
		require.Len(t, entries, 4)
		assert.Equal(t, calendarRefs(hour(77), "cal-a.example.test", "cal-b.example.test"), logEntryBody[AnchorBody](t, entries[3]).OTS)

		// Hour 116: no Rekor anchor was confirmed for 37 hours. The short
		// set is reported again while it is younger than 48 hours; NotifyRoot
		// sends one notice per subject and day.
		ots.set(func(o *fakeOTS) { o.refuse["cal-c.example.test"] = false })
		cp5 := signTestCheckpoint(t, "fifth")
		rekor.setMode("503")
		assert.Equal(t, AnchorSummary{OTSSubmitted: 3}, run(116))
		assert.Equal(t, []string{fmt.Sprintf("ots_calendars_short/checkpoint:%d/map[Accepted:2 Size:%d]", cp4.TreeSize, cp4.TreeSize),
			"anchor_overdue/log/map[Hours:37]"}, f.takeNotices())
		requireLogConsistent(t)
		requireAnchorDeadlines(t, anchorNet.all())

		// The status view counts the anchors by kind and status, shows the
		// newest of each and the recent notices about the log.
		require.NoError(t, model.MarkFpAdminNotice(NoticeAnchorOverdue, "log", hour(116), `{"Hours":37}`))
		require.NoError(t, model.MarkFpAdminNotice(NoticeBankLow, "bank:l1:model-e", hour(117), `{}`))
		status, err := GetLogStatus()
		require.NoError(t, err)
		counts := map[string]int64{}
		for _, g := range status.Anchors {
			counts[g.Kind+"/"+g.Status] = g.Count
		}
		assert.Equal(t, map[string]int64{"ots/confirmed": 11, "ots/pending": 3, "rekor/confirmed": 4, "rekor/prepared": 1}, counts)
		rekor5 := anchorRow(t, cp5.TreeSize, model.FpAnchorKindRekor)
		require.Len(t, status.Anchors, 4)
		assert.Equal(t, LogAnchorGroup{Kind: model.FpAnchorKindRekor, Status: model.FpAnchorStatusPrepared, Count: 1, Latest: LogAnchorStatusRow{
			Id: rekor5.Id, CheckpointSize: cp5.TreeSize, Target: anchorTestRekorURL, CreatedAt: hour(116), Attempts: 1, NextAttemptAt: hour(118), LastError: "http_503",
		}}, status.Anchors[3])
		assert.Equal(t, []LogNoticeView{{Kind: NoticeAnchorOverdue, Subject: "log", LastSentAt: hour(116), SentCount: 1, LastDetail: `{"Hours":37}`}}, status.Notices)
	})

	// Rekor is down from hour 0 to 70 while checkpoints are signed at hours
	// 22, 45, 68 and 91, so sets begin at hours 0, 23, 46, 69 and 92, and
	// the backed-off Rekor anchors are confirmed after newer sets began.
	// Every set still gets exactly one anchor entry: checkpoint 1's entry
	// reached Rekor before the outage (the reply was lost) and is confirmed
	// at hour 78, through the 409 of the stored entry, with that older
	// integrated time; checkpoint 2's entry cannot be appended from its
	// confirmation at hour 77 (one of its receipts is unreadable) until
	// hour 93, when its set is no longer among the 3 newest.
	t.Run("late confirmation", func(t *testing.T) {
		useTestDatabase(t)
		f := useTestLog(t)
		ctx := context.Background()
		anchorNet := useAnchorTestNet(t)
		rekor := newFakeRekor(t, anchorNet)
		ots := newFakeOTS(anchorNet)
		useEasyBitcoinTargets(t)
		setAnchorTestOptions(t, rekor.logID)
		ots.set(func(o *fakeOTS) {
			for _, host := range anchorTestCalendarHosts {
				o.upgrade[host] = "agree"
			}
		})
		_, err := InitLog(ctx)
		require.NoError(t, err)
		cp1, err := model.GetFpCheckpoint(1)
		require.NoError(t, err)
		checkpoints := []*model.FpCheckpoint{cp1}
		start := f.now.Load()
		var unreadable model.FpAnchor
		appended := map[int64][]string{}
		var failedHours []int64
		logged := 0
		rekor.setMode("lost")
		for h := range int64(101) {
			f.now.Store(start + h*3600)
			switch h {
			case 1:
				rekor.setMode("503")
			case 22, 45, 68, 91:
				checkpoints = append(checkpoints, signTestCheckpoint(t, fmt.Sprintf("hour %d", h)))
			case 71:
				rekor.setMode("")
			case 77:
				unreadable = *anchorRow(t, checkpoints[1].TreeSize, model.FpAnchorKindOTS)
				require.NoError(t, model.DB.Model(&model.FpAnchor{}).Where("id = ?", unreadable.Id).Update("receipt", "{").Error)
			case 93:
				require.NoError(t, model.DB.Model(&model.FpAnchor{}).Where("id = ?", unreadable.Id).Update("receipt", unreadable.Receipt).Error)
			}
			if _, err := RunAnchorTask(ctx); err != nil {
				require.ErrorContains(t, err, fmt.Sprintf("the receipt of anchor %d", unreadable.Id), "hour %d", h)
				failedHours = append(failedHours, h)
			}
			entries, err := model.ListFpLogEntries(model.FpLogEntryFilter{Type: string(LogEntryAnchor)}, 0, 0)
			require.NoError(t, err)
			for _, e := range entries[logged:] {
				appended[h] = append(appended[h], e.Subject)
			}
			logged = len(entries)
		}

		subject := func(i int) []string { return []string{checkpointSubject(checkpoints[i].TreeSize)} }
		assert.Equal(t, map[int64][]string{71: subject(3), 76: subject(2), 78: subject(0), 92: subject(4), 93: subject(1)}, appended)
		assert.Equal(t, []int64{77, 78, 79, 80, 81, 82, 83, 84, 85, 86, 87, 88, 89, 90, 91, 92}, failedHours)
		for i, cp := range checkpoints {
			rekorRow := anchorRow(t, cp.TreeSize, model.FpAnchorKindRekor)
			require.NotNil(t, rekorRow, "checkpoint %d", i)
			assert.Equal(t, model.FpAnchorStatusConfirmed, rekorRow.Status, "checkpoint %d", i)
		}
		entry, err := model.GetLatestFpLogEntry(model.DB, model.FpLogEntryFilter{Type: string(LogEntryAnchor), Subject: checkpointSubject(cp1.TreeSize)}, 0)
		require.NoError(t, err)
		require.NotNil(t, entry)
		body := logEntryBody[AnchorBody](t, *entry)
		require.NotNil(t, body.Rekor)
		assert.Equal(t, [2]any{start, 3}, [2]any{body.Rekor.IntegratedTime, len(body.OTS)}, "checkpoint 1 is anchored by the entry Rekor stored before the outage")
		rekor1, err := model.GetFpAnchor(anchorRow(t, cp1.TreeSize, model.FpAnchorKindRekor).Id)
		require.NoError(t, err)
		assert.Equal(t, 1, rekor.count([]byte(rekor1.RequestBody)), "Rekor holds checkpoint 1 once")
		requireLogConsistent(t)
	})
}

// TestAnchorOTS checks the OpenTimestamps proof format and the
// OpenTimestamps anchors. Codec: a hand-assembled proof parses, serializes
// byte for byte in the reference order (pending attestations by URI,
// Bitcoin ones by height), merges an upgrade and makes a .ots file;
// unsupported ops parse; malformed proofs and attestation payloads with
// trailing bytes are refused; the upgrade origin rules; the Bitcoin header
// checks. Anchors: the raw digest is submitted with the OpenTimestamps
// headers and the receipt stored as base64; a pending URI off the
// allowlist is never contacted, nor a host an allowed one redirects to;
// 404 is tried again in 2 hours; agreeing header sources confirm at the
// block time, disagreeing sources, a single source (a host listed twice
// counts once) and the default difficulty floor keep the proof pending;
// the .ots file; the 48 hour notice is sent once and only marked after a
// send; after 14 days the proof fails; every request has a 30 second
// deadline.
func TestAnchorOTS(t *testing.T) {
	t.Run("codec", func(t *testing.T) {
		digest := make([]byte, 32)
		for i := range digest {
			digest[i] = byte(i + 1)
		}
		nonce := bytes.Repeat([]byte{0xaa}, 16)
		uri := "https://cal.example.test"
		bitcoinTag := []byte{0x05, 0x88, 0x96, 0x0d, 0x73, 0xd7, 0x19, 0x01}
		pendingTag := []byte{0x83, 0xdf, 0xe3, 0x0d, 0x2e, 0xf9, 0x0c, 0x8e}
		// Height 300 is ac 02 in LEB128; the URI is 24 bytes.
		bitcoinAtt := slices.Concat([]byte{0x00}, bitcoinTag, []byte{0x02, 0xac, 0x02})
		pendingAtt := slices.Concat([]byte{0x00}, pendingTag, []byte{0x19, 0x18}, []byte(uri))
		// append nonce, sha256, then a fork of two attestations, sorted by
		// tag as the reference client writes them.
		fixture := slices.Concat([]byte{0xf0, 0x10}, nonce, []byte{0x08, 0xff}, bitcoinAtt, pendingAtt)
		stamp, err := parseOTSStamp(fixture, digest)
		require.NoError(t, err)
		sum := sha256.Sum256(slices.Concat(digest, nonce))
		commitment := sum[:]
		leaves := stamp.leaves()
		require.Len(t, leaves, 2)
		assert.Equal(t, [4]any{commitment, uint64(300), commitment, uri}, [4]any{leaves[0].Msg, leaves[0].Att.Height, leaves[1].Msg, leaves[1].Att.URI})
		assert.Equal(t, []OTSPending{{URI: uri, CommitmentHex: hex.EncodeToString(commitment)}}, stamp.pending())
		assert.Equal(t, fixture, stamp.bytes(), "serialization is byte-identical")
		reordered, err := parseOTSStamp(slices.Concat([]byte{0xf0, 0x10}, nonce, []byte{0x08, 0xff}, pendingAtt, bitcoinAtt), digest)
		require.NoError(t, err)
		assert.Equal(t, fixture, reordered.bytes(), "attestations are written in the reference order")
		assert.Same(t, stamp.Edges[0].Next.Edges[0].Next, stamp.find(commitment))
		assert.Nil(t, stamp.find(bytes.Repeat([]byte{0x01}, 32)))

		// An upgrade merges into the node of its commitment, once.
		pendingOnly, err := parseOTSStamp(slices.Concat([]byte{0xf0, 0x10}, nonce, []byte{0x08}, pendingAtt), digest)
		require.NoError(t, err)
		upgrade, err := parseOTSStamp(bitcoinAtt, commitment)
		require.NoError(t, err)
		pendingOnly.find(commitment).merge(upgrade)
		assert.Equal(t, fixture, pendingOnly.bytes())
		pendingOnly.find(commitment).merge(upgrade)
		assert.Equal(t, fixture, pendingOnly.bytes(), "merging again adds nothing")

		// The .ots file: magic, version 1, the sha256 file hash op, the
		// digest and the timestamp.
		magic := []byte("\x00OpenTimestamps\x00\x00Proof\x00\xbf\x89\xe2\xe8\x84\xe8\x92\x94")
		file := otsFile(digest, stamp)
		assert.Equal(t, slices.Concat(magic, []byte{0x01, 0x08}, digest, fixture), file)
		fileDigest, fileStamp, err := parseOTSFile(file)
		require.NoError(t, err)
		assert.Equal(t, [2]any{digest, fixture}, [2]any{fileDigest, fileStamp.bytes()})
		_, _, err = parseOTSFile(slices.Concat([]byte("not a proof"), file))
		assert.ErrorContains(t, err, "bad magic")
		_, _, err = parseOTSFile(slices.Concat(magic, []byte{0x02, 0x08}, digest, fixture))
		assert.ErrorContains(t, err, "unsupported major version 2")

		// An op outside the standard library parses and serializes, but
		// the attestations below it cannot be used.
		opaque := slices.Concat([]byte{0x03}, pendingAtt)
		unsupported, err := parseOTSStamp(opaque, digest)
		require.NoError(t, err)
		assert.Nil(t, unsupported.leaves()[0].Msg)
		assert.Empty(t, unsupported.pending())
		assert.Equal(t, opaque, unsupported.bytes())

		pendingWith := func(u string) []byte {
			var payload, out bytes.Buffer
			putOTSVarbytes(&payload, []byte(u))
			out.WriteByte(0x00)
			out.Write(pendingTag)
			putOTSVarbytes(&out, payload.Bytes())
			return out.Bytes()
		}
		bitcoinWith := func(height []byte) []byte {
			return slices.Concat([]byte{0x00}, bitcoinTag, []byte{byte(len(height))}, height)
		}
		var trailingPayload bytes.Buffer
		putOTSVarbytes(&trailingPayload, []byte(uri))
		trailingPayload.WriteByte(0x00)
		pendingTrailing := slices.Concat([]byte{0x00}, pendingTag, []byte{byte(trailingPayload.Len())}, trailingPayload.Bytes())
		_, err = parseOTSStamp(slices.Concat(bytes.Repeat([]byte{0x08}, otsMaxDepth), bitcoinAtt), digest)
		require.NoError(t, err, "a proof at the depth limit parses")
		refusals := []struct {
			name string
			data []byte
			want string
		}{
			{"unknown op", slices.Concat([]byte{0x42}, bitcoinAtt), "unknown op tag 0x42"},
			{"truncated", fixture[:len(fixture)-1], "truncated"},
			{"trailing bytes", slices.Concat(fixture, []byte{0x00}), "1 trailing bytes"},
			{"illegal URI character", slices.Concat([]byte{0x08}, pendingWith("https://cal.example.test/?x")), "illegal character"},
			{"URI too long", slices.Concat([]byte{0x08}, pendingWith("https://"+strings.Repeat("a", 993))), "more than 1000"},
			{"nested too deeply", slices.Concat(bytes.Repeat([]byte{0x08}, otsMaxDepth+1), bitcoinAtt), "nested too deeply"},
			{"empty append argument", slices.Concat([]byte{0xf0, 0x00}, bitcoinAtt), "empty append"},
			// 4096 is 80 20 in LEB128: the argument fits, the result does not.
			{"result too long", slices.Concat([]byte{0xf0, 0x80, 0x20}, bytes.Repeat([]byte{0x01}, 4096), bitcoinAtt), "more than 4096"},
			// 8193 is 81 40 in LEB128.
			{"payload too long", slices.Concat([]byte{0x00}, bitcoinTag, []byte{0x81, 0x40}), "more than 8192"},
			{"trailing bytes in a pending payload", slices.Concat([]byte{0x08}, pendingTrailing), "trailing bytes in attestation payload"},
			{"trailing bytes in a Bitcoin payload", bitcoinWith([]byte{0xac, 0x02, 0x00}), "trailing bytes in attestation payload"},
		}
		for _, r := range refusals {
			_, err := parseOTSStamp(r.data, digest)
			assert.ErrorContains(t, err, r.want, r.name)
		}

		// Attestations of one tag are written in the reference client's
		// order, pending ones by URI and Bitcoin ones by height rather than
		// by their encoded payload, and a known attestation is written from
		// its URI or height, so a non-canonical height becomes canonical.
		// 200 is c8 01 and 300 is ac 02 in LEB128.
		ordered := []struct {
			name        string
			input, want []byte
		}{
			{"pending attestations by URI",
				slices.Concat([]byte{0xff}, pendingWith("https://b.example.test"), pendingWith("https://aa.example.test")),
				slices.Concat([]byte{0xff}, pendingWith("https://aa.example.test"), pendingWith("https://b.example.test"))},
			{"Bitcoin attestations by height",
				slices.Concat([]byte{0xff}, bitcoinWith([]byte{0xac, 0x02}), bitcoinWith([]byte{0xc8, 0x01})),
				slices.Concat([]byte{0xff}, bitcoinWith([]byte{0xc8, 0x01}), bitcoinWith([]byte{0xac, 0x02}))},
			{"a non-canonical height", bitcoinWith([]byte{0xac, 0x82, 0x00}), bitcoinWith([]byte{0xac, 0x02})},
		}
		for _, o := range ordered {
			parsed, err := parseOTSStamp(o.input, digest)
			require.NoError(t, err, o.name)
			assert.Equal(t, o.want, parsed.bytes(), o.name)
		}

		// Upgrades are fetched from the calendar the digest went to or an
		// https origin on the upgrade host list, nothing else.
		bases := []struct {
			uri, base string
			ok        bool
		}{
			{"https://cal-a.example.test", "https://cal-a.example.test", true},
			{"https://upgrade.example.test", "https://upgrade.example.test", true},
			{"https://Upgrade.Example.Test:443/", "https://upgrade.example.test", true},
			{"http://upgrade.example.test", "", false},
			{"https://upgrade.example.test:8443", "", false},
			{"https://upgrade.example.test/calendar", "", false},
			{"https://upgrade.example.test?x=1", "", false},
			{"https://user@upgrade.example.test", "", false},
			{"https://evil.example.test", "", false},
			{"https://upgrade.example.test.evil.example.test", "", false},
		}
		for _, b := range bases {
			base, ok := otsUpgradeBase(b.uri, "https://cal-a.example.test", []string{anchorTestUpgradeHost})
			assert.Equal(t, [2]any{b.base, b.ok}, [2]any{base, ok}, b.uri)
		}

		// Bitcoin headers: the hash and merkle root must match and the
		// proof of work must meet both the header's target and the floor
		// of 2^190.
		assert.Equal(t, new(big.Int).Lsh(big.NewInt(1), 190), btcMaxTarget)
		merkleRoot := bytes.Repeat([]byte{0x42}, 32)
		header := mineTestBTCHeader(merkleRoot, 1_800_000_000, false)
		parsed, err := parseBTCHeader(header)
		require.NoError(t, err)
		missed, err := parseBTCHeader(mineTestBTCHeader(merkleRoot, 1_800_000_000, true))
		require.NoError(t, err)
		negative := slices.Clone(header)
		binary.LittleEndian.PutUint32(negative[72:76], 0x20800000)
		negativeParsed, err := parseBTCHeader(negative)
		require.NoError(t, err)
		_, err = parseBTCHeader(header[:79])
		assert.ErrorIs(t, err, errBTCHeaderMismatch)
		easy, _ := btcCompactTarget(0x207fffff)
		checks := []struct {
			name   string
			header btcHeader
			hash   string
			root   []byte
			floor  *big.Int
			want   error
		}{
			{"a header meeting its target", parsed, parsed.Hash, merkleRoot, easy, nil},
			{"the default difficulty floor", parsed, parsed.Hash, merkleRoot, btcMaxTarget, errBTCProofOfWork},
			{"a hash above the target", missed, missed.Hash, merkleRoot, easy, errBTCProofOfWork},
			{"another merkle root", parsed, parsed.Hash, bytes.Repeat([]byte{0x43}, 32), easy, errBTCHeaderMismatch},
			{"another block's hash", parsed, missed.Hash, merkleRoot, easy, errBTCHeaderMismatch},
			{"a negative target", negativeParsed, negativeParsed.Hash, merkleRoot, easy, errBTCProofOfWork},
		}
		defaultFloor := btcMaxTarget
		for _, c := range checks {
			btcMaxTarget = c.floor
			err := checkBTCHeader(c.header, c.hash, c.root)
			btcMaxTarget = defaultFloor
			if c.want == nil {
				assert.NoError(t, err, c.name)
			} else {
				assert.ErrorIs(t, err, c.want, c.name)
			}
		}
	})

	t.Run("anchors", func(t *testing.T) {
		useTestDatabase(t)
		f := useTestLog(t)
		ctx := context.Background()
		anchorNet := useAnchorTestNet(t)
		rekor := newFakeRekor(t, anchorNet)
		ots := newFakeOTS(anchorNet)
		useEasyBitcoinTargets(t)
		setAnchorTestOptions(t, rekor.logID)
		uris := map[string]string{
			"cal-a.example.test": "https://cal-a.example.test",
			"cal-b.example.test": "https://" + anchorTestUpgradeHost,
			"cal-c.example.test": "https://" + anchorTestEvilHost,
		}
		ots.set(func(o *fakeOTS) { maps.Copy(o.pending, uris) })
		_, err := InitLog(ctx)
		require.NoError(t, err)
		cp, err := model.GetFpCheckpoint(1)
		require.NoError(t, err)
		digest := sha256.Sum256([]byte(cp.SignedNote))
		start := f.now.Load()
		hour := func(h int64) int64 { return start + h*3600 }
		run := func(h int64) AnchorSummary {
			t.Helper()
			f.now.Store(hour(h))
			summary, err := RunAnchorTask(ctx)
			require.NoError(t, err, "hour %d", h)
			return summary
		}
		otsRows := func() map[string]model.FpAnchor {
			t.Helper()
			rows, err := model.ListFpAnchors(0, 1, 0)
			require.NoError(t, err)
			byHost := map[string]model.FpAnchor{}
			for _, row := range rows {
				if row.Kind == model.FpAnchorKindOTS {
					byHost[strings.TrimPrefix(row.Target, "https://")] = row
				}
			}
			return byHost
		}
		receiptOf := func(a model.FpAnchor) OTSReceipt {
			t.Helper()
			var receipt OTSReceipt
			require.NoError(t, common.UnmarshalJsonStr(string(a.Receipt), &receipt))
			return receipt
		}
		commitment := func(host string) []byte { return fakeOTSCommitment(digest[:], host) }

		// Hour 0: each calendar gets the raw digest with the
		// OpenTimestamps headers; its reply is stored verbatim as base64.
		assert.Equal(t, AnchorSummary{Rekor: 1, OTSSubmitted: 3, AnchorEntries: 1}, run(0))
		var submits []anchorTestRequest
		for _, r := range anchorNet.take() {
			if r.Path == "/digest" {
				submits = append(submits, r)
			}
		}
		require.Len(t, submits, 3)
		for _, r := range submits {
			assert.Equal(t, [4]any{http.MethodPost, digest[:], "application/vnd.opentimestamps.v1", "application/x-www-form-urlencoded"},
				[4]any{r.Method, r.Body, r.Header.Get("Accept"), r.Header.Get("Content-Type")}, r.Host)
		}
		rows := otsRows()
		require.Len(t, rows, 3)
		for host, uri := range uris {
			row := rows[host]
			reply := base64.StdEncoding.EncodeToString(fakeCalendarStamp(digest[:], host, uri).bytes())
			assert.Equal(t, OTSReceipt{Calendar: "https://" + host, SubmittedAt: start, ReceiptB64: reply, TimestampB64: reply,
				Pending: []OTSPending{{URI: uri, CommitmentHex: hex.EncodeToString(commitment(host))}}}, receiptOf(row), host)
			assert.Equal(t, [3]any{model.FpAnchorStatusPending, hour(6), hex.EncodeToString(digest[:])}, [3]any{row.Status, row.NextAttemptAt, row.Digest}, host)
			assert.False(t, strings.ContainsFunc(string(row.Receipt), func(r rune) bool { return r < 0x20 || r > 0x7e }), "the receipt is ASCII text")
		}

		// Hour 6: no proof is in a block yet: cal-a answers 404, and the
		// allowlisted upgrade host of cal-b redirects to a host off the
		// list, which is not followed. Each is asked again in 2 hours. The
		// pending URI off the allowlist is never contacted.
		ots.set(func(o *fakeOTS) { o.upgrade[anchorTestUpgradeHost] = "redirect" })
		assert.Equal(t, AnchorSummary{}, run(6))
		assert.Equal(t, []string{
			"GET cal-a.example.test/timestamp/" + hex.EncodeToString(commitment("cal-a.example.test")),
			"GET upgrade.example.test/timestamp/" + hex.EncodeToString(commitment("cal-b.example.test")),
		}, describeAnchorRequests(anchorNet.take()))
		rows = otsRows()
		for host, lastError := range map[string]string{"cal-a.example.test": "", "cal-b.example.test": "http_302", "cal-c.example.test": "pending_uri_not_allowed"} {
			assert.Equal(t, [3]any{model.FpAnchorStatusPending, hour(8), lastError}, [3]any{rows[host].Status, rows[host].NextAttemptAt, rows[host].LastError}, host)
		}

		// Hour 8: cal-a's proof reaches a block both header sources agree
		// on and is confirmed at the block's time. cal-b's proof names a
		// block btc-b reports another header for: it stays pending.
		ots.set(func(o *fakeOTS) {
			o.upgrade["cal-a.example.test"] = "agree"
			o.upgrade[anchorTestUpgradeHost] = "disagree"
		})
		assert.Equal(t, AnchorSummary{OTSConfirmed: 1}, run(8))
		rows = otsRows()
		confirmedA := rows["cal-a.example.test"]
		receiptA := receiptOf(confirmedA)
		require.NotNil(t, receiptA.Bitcoin)
		heightA := ots.heightOf("cal-a.example.test", commitment("cal-a.example.test"))
		var headerA []byte
		ots.set(func(o *fakeOTS) { headerA = o.headers["btc-a.example.test"][heightA] })
		parsedA, err := parseBTCHeader(headerA)
		require.NoError(t, err)
		blockTime := hour(8) - 600
		assert.Equal(t, OTSBitcoin{Height: heightA, BlockHash: parsedA.Hash, MerkleRoot: hex.EncodeToString(parsedA.MerkleRoot), BlockTime: blockTime,
			Sources: []string{"https://btc-a.example.test/api", "https://btc-b.example.test/api"}}, *receiptA.Bitcoin)
		assert.Equal(t, [3]any{model.FpAnchorStatusConfirmed, blockTime, ""}, [3]any{confirmedA.Status, confirmedA.ConfirmedAt, confirmedA.LastError})
		assert.Equal(t, [3]any{model.FpAnchorStatusPending, "btc_sources_disagree", hour(10)},
			[3]any{rows["cal-b.example.test"].Status, rows["cal-b.example.test"].LastError, rows["cal-b.example.test"].NextAttemptAt})
		assert.Nil(t, receiptOf(rows["cal-b.example.test"]).Bitcoin)

		// The .ots file of cal-a's anchor holds the stored timestamp with
		// the Bitcoin attestation of the block's merkle root; anchors
		// without a proof have no file.
		file, err := LogAnchorOTSFile(confirmedA.Id)
		require.NoError(t, err)
		fileDigest, fileStamp, err := parseOTSFile(file)
		require.NoError(t, err)
		stored, err := base64.StdEncoding.DecodeString(receiptA.TimestampB64)
		require.NoError(t, err)
		assert.Equal(t, [2]any{digest[:], stored}, [2]any{fileDigest, fileStamp.bytes()})
		var attested []otsLeaf
		for _, leaf := range fileStamp.leaves() {
			if leaf.Att.Tag == otsAttBitcoin {
				attested = append(attested, leaf)
			}
		}
		require.Len(t, attested, 1)
		assert.Equal(t, [2]any{heightA, parsedA.MerkleRoot}, [2]any{attested[0].Att.Height, attested[0].Msg})
		for _, id := range []int64{anchorRow(t, 1, model.FpAnchorKindRekor).Id, 999_999} {
			_, err := LogAnchorOTSFile(id)
			key, params := fpMessageKey(t, err)
			assert.Equal(t, [2]any{"Anchor {{id}} has no OpenTimestamps proof", map[string]any{"id": id}}, [2]any{key, params})
		}

		// Hour 10: btc-b does not answer, and one source is not enough.
		// Hour 12: btc-b agrees, but the sources list btc-a twice, and one
		// host is still one source. Hour 14: both hosts agree, but the
		// header's easy target is above the default floor. Hour 16: with
		// easy targets it is confirmed.
		ots.set(func(o *fakeOTS) { o.down["btc-b.example.test"] = true })
		assert.Equal(t, AnchorSummary{}, run(10))
		assert.Equal(t, "btc_sources_disagree", otsRows()["cal-b.example.test"].LastError)
		heightB := ots.heightOf(anchorTestUpgradeHost, commitment("cal-b.example.test"))
		ots.set(func(o *fakeOTS) {
			o.down["btc-b.example.test"] = false
			o.headers["btc-b.example.test"][heightB] = o.headers["btc-a.example.test"][heightB]
		})
		setFingerprintOptions(t, map[string]string{"log_btc_header_sources": `["https://btc-a.example.test/api","https://BTC-A.example.test/api/"]`})
		require.Equal(t, []string{"https://btc-a.example.test/api", "https://btc-a.example.test/api"}, operation_setting.GetFingerprintSetting().BTCHeaderSources())
		assert.Equal(t, AnchorSummary{}, run(12))
		assert.Equal(t, [2]any{model.FpAnchorStatusPending, "btc_sources_disagree"}, [2]any{otsRows()["cal-b.example.test"].Status, otsRows()["cal-b.example.test"].LastError})
		setAnchorTestOptions(t, rekor.logID)
		easy := btcMaxTarget
		btcMaxTarget = new(big.Int).Lsh(big.NewInt(1), 190)
		assert.Equal(t, AnchorSummary{}, run(14))
		btcMaxTarget = easy
		assert.Equal(t, [2]any{model.FpAnchorStatusPending, "btc_proof_of_work"}, [2]any{otsRows()["cal-b.example.test"].Status, otsRows()["cal-b.example.test"].LastError})
		assert.Equal(t, AnchorSummary{OTSConfirmed: 1}, run(16))
		confirmedB := otsRows()["cal-b.example.test"]
		assert.Equal(t, [3]any{model.FpAnchorStatusConfirmed, hour(8) - 600, heightB}, [3]any{confirmedB.Status, confirmedB.ConfirmedAt, receiptOf(confirmedB).Bitcoin.Height})

		// Hour 48: cal-c's proof is still pending. A notice that is not
		// sent leaves alerted_at 0; hour 50 sends it and marks the anchor;
		// hour 52 sends nothing.
		pendingC := otsRows()["cal-c.example.test"]
		f.takeNotices()
		var unsent []string
		recorder := logRootNotice
		logRootNotice = func(kind, subject string, params map[string]any) (bool, error) {
			unsent = append(unsent, kind+"/"+subject)
			return false, nil
		}
		assert.Equal(t, AnchorSummary{}, run(48))
		logRootNotice = recorder
		assert.Contains(t, unsent, fmt.Sprintf("ots_unconfirmed/anchor:%d", pendingC.Id))
		assert.Zero(t, otsRows()["cal-c.example.test"].AlertedAt)
		assert.Equal(t, AnchorSummary{}, run(50))
		assert.Equal(t, []string{fmt.Sprintf("ots_unconfirmed/anchor:%d/map[Id:%d Size:1]", pendingC.Id, pendingC.Id)},
			noticesOfKind(f.takeNotices(), NoticeOTSUnconfirmed))
		assert.Equal(t, hour(50), otsRows()["cal-c.example.test"].AlertedAt)
		assert.Equal(t, AnchorSummary{}, run(52))
		assert.Empty(t, noticesOfKind(f.takeNotices(), NoticeOTSUnconfirmed), "the notice is sent once")
		status, err := GetLogStatus()
		require.NoError(t, err)
		require.Len(t, status.Anchors, 3)
		assert.Equal(t, LogAnchorGroup{Kind: model.FpAnchorKindOTS, Status: model.FpAnchorStatusPending, Count: 1, Latest: LogAnchorStatusRow{
			Id: pendingC.Id, CheckpointSize: 1, Target: "https://cal-c.example.test", CreatedAt: start, NextAttemptAt: hour(54),
			LastError: "pending_uri_not_allowed", AlertedAt: hour(50),
		}}, status.Anchors[1])

		// After 14 days the proof fails.
		assert.Equal(t, AnchorSummary{}, run(14*24))
		failedC := otsRows()["cal-c.example.test"]
		assert.Equal(t, [2]any{model.FpAnchorStatusFailed, "not confirmed within 14 days; pending_uri_not_allowed"}, [2]any{failedC.Status, failedC.LastError})
		assert.Equal(t, AnchorSummary{}, run(14*24+2))

		requireAnchorDeadlines(t, anchorNet.all())
		for _, r := range anchorNet.all() {
			assert.NotEqual(t, anchorTestEvilHost, r.Host, "a host off the allowlist is never contacted, directly or through a redirect")
		}
	})
}

// ---------------------------------------------------------------------------
// The golden log fixture of cmd/fpverify
// ---------------------------------------------------------------------------

// The golden fixtures of the offline verifier, written by
// TestTransparencyLogGoldenFixture; goldenUpdateEnv=1 regenerates them.
var (
	goldenLogFixture        = filepath.Join("..", "..", "cmd", "fpverify", "testdata", "log_v1.json")
	goldenCPVectors         = filepath.Join("..", "..", "cmd", "fpverify", "testdata", "cp_vectors.json")
	goldenSameOriginBundle  = filepath.Join("..", "..", "cmd", "fpverify", "testdata", "eval_bundle_same_origin.json")
	goldenCrossOriginBundle = filepath.Join("..", "..", "cmd", "fpverify", "testdata", "eval_bundle_cross_origin.json")
)

// goldenLabOrigin is the origin of the test-only lab log that the
// cross-origin bundle of the golden fixture cites.
const goldenLabOrigin = "lab.example.test/fingerprint-log"

// goldenLabRun is a finished lab evaluation run of model-a in the golden
// fixture: its tag, start, result, the p of its KBF layer (nil for an
// inconclusive layer), its purity flags (JSON) and hard evidence, the stop
// reason of an aborted run, and the probes it sent.
type goldenLabRun struct {
	scenario string
	start    int64
	result   string
	p        *float64
	flags    string
	hard     []string
	stop     string
	probes   int
}

// createGoldenLabRun stores r as a finished lab evaluation run of model-a
// under version, citing baselineID and the KBF batch batchID, with its
// audit record and, when it sent probes, two probe results.
func createGoldenLabRun(t *testing.T, version string, baselineID int64, batchID string, r goldenLabRun) {
	t.Helper()
	run := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, TriggerKind: model.FpTriggerEval, TriggerRef: "eval:" + r.scenario,
		ModelKey: "model-a", RunnerId: "local", MethodVersion: version, BaselineId: baselineID, BatchIds: model.LongText(`["` + batchID + `"]`),
		ScheduledAt: r.start - 60, StartedAt: r.start, FinishedAt: r.start + 120, WindowEnd: r.start + 3600, Status: model.FpRunStatusSucceeded,
		NetworkPolicy: model.FpNetworkPolicyLab, ProbesSent: r.probes, Result: r.result, DecisionReason: "p_audit_above_alpha", PurityFlags: r.flags,
		Seed: fmt.Sprintf("%016x", r.start), PlanHash: strings.Repeat(fmt.Sprintf("%02x", r.start%256), 32), LogIndex: model.FpLogIndexNone}
	kbf := judge.KBFResult{N: 3, Inconclusive: true}
	if r.p != nil {
		run.ValidLayers, run.PAudit, kbf.P, kbf.Inconclusive = 1, *r.p, *r.p, false
	}
	if r.stop != "" {
		run.Status, run.DecisionReason = model.FpRunStatusFailed, r.stop
	}
	record := AuditRecord{Version: AuditRecordVersionV1, Seed: run.Seed, PlanHash: run.PlanHash, WindowStart: run.ScheduledAt, WindowEnd: run.WindowEnd,
		KBF: &AuditKBF{BatchID: batchID, Result: kbf}, Decision: judge.Decision{Result: r.result, HardEvidence: r.hard}}
	run.LayerResults = model.LongText(testJSON(t, record))
	require.NoError(t, model.CreateFpRun(run))
	if r.probes == 0 {
		return
	}
	require.NoError(t, model.InsertFpProbeResults(model.DB, []model.FpProbeResult{
		{RunId: run.Id, Layer: LayerKBF, Source: sourceAudited, ProbeId: "item-1", AnswerNorm: "20", Valid: true, Match: 1},
		{RunId: run.Id, Layer: LayerKBF, Source: sourceAudited, ProbeId: "item-2", RequestIdx: 1, AnswerNorm: "22", Valid: true, Match: 1},
	}))
}

const goldenUpdateEnv = "FP_GOLDEN_UPDATE"

// useMemoryAnchorNet is useAnchorTestNet without the TLS test server: the
// handler of each request's host serves it in memory, so no TLS handshake
// draws from crypto/rand between the draws of the code under test.
func useMemoryAnchorNet(t *testing.T) *anchorTestNet {
	t.Helper()
	n := &anchorTestNet{hosts: map[string]http.HandlerFunc{}}
	n.next = memoryAnchorTransport{n: n}
	previous := configuredDeps.Load()
	var d Deps
	if previous != nil {
		d = *previous
	}
	d.HTTPClient = &http.Client{Transport: n}
	Configure(d)
	t.Cleanup(func() { configuredDeps.Store(previous) })
	return n
}

type memoryAnchorTransport struct {
	n *anchorTestNet
}

func (m memoryAnchorTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	m.n.mu.Lock()
	handler := m.n.hosts[r.URL.Host]
	m.n.mu.Unlock()
	r = r.Clone(r.Context())
	r.Host = r.URL.Host
	if r.Body == nil {
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	if handler == nil {
		http.NotFound(w, r)
	} else {
		handler(w, r)
	}
	res := w.Result()
	res.Request = r
	return res, nil
}

// goldenField is a member of a golden JSON file: value on one line, or
// lines one element per line.
type goldenField struct {
	name  string
	value any
	lines []any
}

// goldenJSON writes fields as a JSON object, each value encoded by
// common.Marshal, so that a change shows as a changed line.
func goldenJSON(t *testing.T, fields []goldenField) []byte {
	t.Helper()
	var b bytes.Buffer
	write := func(v any) {
		text, err := common.Marshal(v)
		require.NoError(t, err)
		b.Write(text)
	}
	b.WriteString("{\n")
	for i, f := range fields {
		write(f.name)
		b.WriteString(": ")
		if f.lines == nil {
			write(f.value)
		} else {
			b.WriteString("[")
			for j, e := range f.lines {
				if j > 0 {
					b.WriteString(",")
				}
				b.WriteString("\n")
				write(e)
			}
			b.WriteString("\n]")
		}
		if i < len(fields)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.Bytes()
}

// compareGolden compares got with the golden file at path, or writes it
// there when goldenUpdateEnv is 1.
func compareGolden(t *testing.T, path string, got []byte) {
	t.Helper()
	if os.Getenv(goldenUpdateEnv) == "1" {
		require.NoError(t, os.WriteFile(path, got, 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "regenerate %s with %s=1", path, goldenUpdateEnv)
	if bytes.Equal(want, got) {
		return
	}
	wantLines, gotLines := strings.Split(string(want), "\n"), strings.Split(string(got), "\n")
	clip := func(s string) string {
		if len(s) > 300 {
			return s[:300] + "..."
		}
		return s
	}
	for i := range max(len(wantLines), len(gotLines)) {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			t.Fatalf("%s differs from what the service builds now at line %d (regenerate with %s=1 if the change is intended):\nwant %s\ngot  %s",
				path, i+1, goldenUpdateEnv, clip(w), clip(g))
		}
	}
}

// goldenRekorOnline is what Rekor serves later for an anchored entry: the
// entry reply in Rekor's grown tree, and the consistency proof from the
// tree of the stored receipt to it.
type goldenRekorOnline struct {
	UUID          string `json:"uuid"`
	EntryReplyB64 string `json:"entry_reply_b64"`
	FirstSize     int64  `json:"first_size"`
	LastSize      int64  `json:"last_size"`
	Proof         struct {
		RootHash string   `json:"rootHash"`
		Hashes   []string `json:"hashes"`
	} `json:"proof"`
}

// TestTransparencyLogGoldenFixture builds a synthetic transparency log with
// the service code and writes what the public log endpoints serve for it to
// cmd/fpverify/testdata/log_v1.json, which cmd/fpverify's tests verify:
// every checkpoint, entry (with its subject), inclusion proof (of every
// entry in every checkpoint's tree), consistency proof (between every two
// checkpoints), anchor and the public keys, with the Bitcoin headers and
// the later Rekor replies the verifier fetches online, and the test-only
// keys and Rekor log id. The log holds genesis (keys, method, a baseline
// and its two calibration evaluations), two committed KBF batches, an
// anchor set (Rekor and three calendars) with its anchor entry, an e2e
// audit, its confirm audit and a channel audit of one batch, a state
// change, an incident, a drift entry and an annotation, a calendar proof
// confirmed in a Bitcoin block, a log key rotation with a dual-signed
// checkpoint, the retirement by uses and the reveal of the batch, and a
// second anchor set the next UTC day. After that checkpoint (size 19) come
// the spec §13.1 evaluations (dt §3.10, §13.3): a method version
// registering five criteria, then the eval entries (source e2e_evaluation)
// of two lab evidence bundles of model-a, written to
// eval_bundle_same_origin.json and eval_bundle_cross_origin.json: one of
// lab runs in this log's own database, built at the checkpoint after that
// method entry and imported here (same origin), and one built in a second
// database by a test-only lab log of its own origin and key, whose method
// version has another name, imported here (cross origin). Their runs cover
// every event kind of the criteria (result, hard evidence, purity flag,
// layer p), an aborted run, a null p_audit, an unsent run and a key
// without runs. It also writes cp_vectors.json, the 95 % Clopper–Pearson
// intervals of stats.ClopperPearson the verifier recomputes.
//
// The files are compared byte for byte; FP_GOLDEN_UPDATE=1 writes them
// instead. The randomness (batch ids and nonces, the label keys, ECDSA
// signatures) comes from cryptotest.SetGlobalRandom and the network is in
// memory, so the files are the same on every database. A Go release that
// changes how its crypto draws randomness changes them; they are then
// regenerated.
func TestTransparencyLogGoldenFixture(t *testing.T) {
	useTestDatabase(t)
	f := useTestLog(t)
	cryptotest.SetGlobalRandom(t, 14)
	ctx := context.Background()
	anchorNet := useMemoryAnchorNet(t)
	rekor := newFakeRekor(t, anchorNet)
	ots := newFakeOTS(anchorNet)
	useEasyBitcoinTargets(t)
	setAnchorTestOptions(t, rekor.logID)
	setFingerprintOptions(t, map[string]string{"batch_max_uses": "2", "reveal_delay_days": "1"})
	const hour, day = int64(3600), int64(86400)
	at := func(offset int64) { f.now.Store(logTestNow + offset) }
	sign := func(offset, size int64) {
		t.Helper()
		at(offset)
		result, err := SignCheckpoint(ctx)
		require.NoError(t, err)
		require.Equal(t, [2]any{true, size}, [2]any{result.Created, result.TreeSize})
	}
	lifecycle := func(offset int64) LifecycleSummary {
		t.Helper()
		at(offset)
		summary, err := RunBatchLifecycle(ctx, logTestNow+offset)
		require.NoError(t, err)
		return summary
	}
	anchorRun := func(offset int64) AnchorSummary {
		t.Helper()
		at(offset)
		summary, err := RunAnchorTask(ctx)
		require.NoError(t, err)
		return summary
	}

	// Genesis: the method, a baseline listing two KBF drafts, and its
	// calibration evaluations with their exact intervals.
	_, err := ActivateMethod(CurrentMethodDefinition(nil), logTestNow-1000)
	require.NoError(t, err)
	method, err := model.GetActiveFpMethodVersion()
	require.NoError(t, err)
	k1, _, err := BuildBatch("model-a", method.Version, kbfTestItems(t, 3))
	require.NoError(t, err)
	k2, _, err := BuildBatch("model-a", method.Version, kbfTestItems(t, 3))
	require.NoError(t, err)
	data := testBaselineData(t, "model-a")
	data["kbf"].(map[string]any)["batch_ids"] = []string{k1.BatchId, k2.BatchId}
	calibration := CalibrationReport{
		Honest:      CalibrationScenario{Runs: 200, PassRate: 0.9, Layers: map[string]CalibrationLayer{judge.LayerKBF: {Valid: 200}}},
		Acceptance:  CalibrationAcceptance{FPR: 0.005, FPRUpper95: 0.0276},
		Distinguish: map[string]float64{"model-b": 0.97},
	}
	baseline := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: method.Version, CapturedAt: logTestNow - 500,
		Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, data)), Calibration: model.LongText(testJSON(t, calibration)),
		LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, baseline))
	for _, row := range []*model.FpProbeBatch{k1, k2} {
		row.BaselineId = baseline.Id
		require.NoError(t, model.CreateFpProbeBatch(model.DB, row))
	}
	honestLo, honestHi := stats.ClopperPearson(1, 200, 0.95)
	substitutionLo, substitutionHi := stats.ClopperPearson(97, 100, 0.95)
	require.NoError(t, model.InsertFpEvalResults(model.DB, []model.FpEvalResult{
		{MethodVersion: method.Version, BaselineId: baseline.Id, Scenario: "honest", N: 200, Detections: 1, CiLo: honestLo, CiHi: honestHi,
			FprValues: `{"p_audit":[0.5,0.01,0.2]}`},
		{MethodVersion: method.Version, BaselineId: baseline.Id, Scenario: "substitution/model-b", N: 100, Detections: 97,
			CiLo: substitutionLo, CiHi: substitutionHi, FprValues: `{"p_audit":[0.001]}`},
	}))
	at(0)
	_, err = InitLog(ctx)
	require.NoError(t, err)
	method, err = model.GetActiveFpMethodVersion()
	require.NoError(t, err)
	baseline, err = model.GetFpBaseline(baseline.Id)
	require.NoError(t, err)

	// The drafts are committed, anchored with the checkpoint that covers
	// their commits, and activated.
	assert.Equal(t, 2, lifecycle(60).Committed)
	sign(120, 7)
	assert.Equal(t, AnchorSummary{Rekor: 1, OTSSubmitted: 3, AnchorEntries: 1}, anchorRun(180))
	assert.Equal(t, 2, lifecycle(240).Activated)

	// Audits of k1: an e2e run and its confirm run use the batch, a channel
	// diagnosis reuses it.
	logAudit := func(offset int64, run *model.FpRun, use bool) int64 {
		t.Helper()
		at(offset)
		run.ModelKey, run.RunnerId, run.MethodVersion, run.BaselineId = "model-a", "local", method.Version, baseline.Id
		run.BatchIds = model.LongText(`["` + k1.BatchId + `"]`)
		run.ScheduledAt, run.StartedAt, run.FinishedAt, run.WindowEnd = logTestNow+offset-90, logTestNow+offset-60, logTestNow+offset-10, logTestNow+offset+3600
		run.Status, run.NetworkPolicy, run.ValidLayers, run.ProbesSent, run.LogIndex = model.FpRunStatusSucceeded, model.FpNetworkPolicyPublic, 1, 3, model.FpLogIndexNone
		run.Seed, run.PlanHash = fmt.Sprintf("%016x", offset), strings.Repeat(fmt.Sprintf("%02x", offset%256), 32)
		require.NoError(t, model.CreateFpRun(run))
		record := AuditRecord{Version: AuditRecordVersionV1, Seed: run.Seed, PlanHash: run.PlanHash, WindowStart: run.ScheduledAt, WindowEnd: run.WindowEnd,
			KBF:      &AuditKBF{BatchID: k1.BatchId, Result: judge.KBFResult{N: 3, K: 0, P: run.PAudit}},
			Decision: judge.Decision{Result: run.Result}}
		rows := []model.FpProbeResult{
			{Layer: LayerKBF, Source: sourceAudited, ProbeId: "item-1", AnswerNorm: "20", Valid: true, Match: 1},
			{Layer: LayerKBF, Source: sourceAudited, ProbeId: "item-2", RequestIdx: 1, AnswerNorm: "22", Valid: true, Match: 1},
		}
		entry, appended, err := AppendForSubject(ctx, nil, func(tx *gorm.DB) (LogAppend, error) {
			return NewAuditEntry(tx, run, record, rows)
		}, func(tx *gorm.DB, e AppendedEntry) error {
			if use {
				ok, err := IncrementFpProbeBatchUses(tx, k1.BatchId)
				if err != nil || !ok {
					return errors.Join(err, errors.New("no use of the batch left"))
				}
			}
			return model.SetFpLogIndex(tx, &model.FpRun{}, run.Id, e.Index)
		})
		require.NoError(t, err)
		require.True(t, appended)
		return entry.Index
	}
	e2e := &model.FpRun{Kind: model.FpRunKindE2E, Path: model.FpPathE2E, TriggerKind: "schedule", Result: judge.ResultPass, PAudit: 0.42,
		DecisionReason: "p_audit_above_alpha"}
	e2eIndex := logAudit(300, e2e, true)
	confirmIndex := logAudit(400, &model.FpRun{Kind: model.FpRunKindConfirm, Path: model.FpPathE2E, TriggerKind: "confirm", ConfirmOf: e2e.Id,
		Result: judge.ResultPass, PAudit: 0.37, DecisionReason: "p_audit_above_alpha"}, true)
	channelIndex := logAudit(500, &model.FpRun{Kind: model.FpRunKindChannel, Path: model.FpPathChannel, TriggerKind: "admin", ChannelId: 4242,
		Result: judge.ResultPass, PAudit: 0.51, DecisionReason: "p_audit_above_alpha"}, false)
	require.Equal(t, [3]int64{8, 9, 10}, [3]int64{e2eIndex, confirmIndex, channelIndex})

	// The entries no service code appends yet, with their typed bodies.
	appendTyped := func(offset int64, typ LogEntryType, subject string, body any, writeBack func(tx *gorm.DB, e AppendedEntry) error) {
		t.Helper()
		at(offset)
		_, appended, err := AppendForSubject(ctx, nil, func(*gorm.DB) (LogAppend, error) {
			return LogAppend{Type: typ, Body: body, ModelKey: "model-a", Subject: subject}, nil
		}, writeBack)
		require.NoError(t, err)
		require.True(t, appended)
	}
	appendTyped(560, LogEntryStateChange, "model:model-a", StateChangeBody{Model: "model-a", Path: model.FpPathE2E, From: "suspect", To: "healthy",
		Reason: "confirm_pass", PurityFlags: []string{}, At: logTestNow + 560, AuditLogIndexes: []int64{e2eIndex, confirmIndex},
		BaselineLogIndex: baseline.LogIndex}, nil)
	label, err := ChannelLabel(model.DB, 4242)
	require.NoError(t, err)
	appendTyped(570, LogEntryIncident, "incident:1", IncidentBody{IncidentID: 1, Model: "model-a", Event: "action", At: logTestNow + 570,
		TriggerLogIndexes: []int64{e2eIndex}, Action: "channel_diagnosis", ChannelLabel: label, AuditLogIndex: channelIndex,
		Result: judge.ResultPass, Note: "Diagnosed"}, nil)
	drift := &model.FpRun{Kind: model.FpRunKindDrift, ModelKey: "model-a", NetworkPolicy: model.FpNetworkPolicyPublic, Status: model.FpRunStatusSucceeded,
		BatchIds: "[]", LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpRun(drift))
	appendTyped(580, LogEntryDrift, fmt.Sprintf("run:%d", drift.Id), DriftBody{Model: "model-a", SourceType: SourceTypeOfficial,
		BaselineLogIndex: baseline.LogIndex, MethodVersion: method.Version, MethodLogIndex: method.LogIndex, RunID: drift.Id, CheckedAt: logTestNow + 580,
		Layers: []AuditLayer{{Layer: LayerKBF, Role: AuditModeScored, P: new(0.4), Valid: true, N: 3, Detail: []byte(`{}`)}},
		PDrift: new(0.4), Decision: "pass", KBF: &DriftKBF{P0Registered: 0.08, K: 0, N: 3, P0Remeasured: 0.07}},
		func(tx *gorm.DB, e AppendedEntry) error {
			return model.SetFpLogIndex(tx, &model.FpRun{}, drift.Id, e.Index)
		})
	at(590)
	_, err = AppendAnnotation(ctx, e2eIndex, "Synthetic audit re-checked")
	require.NoError(t, err)
	sign(600, 15)

	// cal-a's proof reaches a Bitcoin block; cal-b's and cal-c's stay
	// pending.
	ots.set(func(o *fakeOTS) { o.upgrade["cal-a.example.test"] = "agree" })
	assert.Equal(t, AnchorSummary{OTSConfirmed: 1}, anchorRun(180+6*hour))

	// The log key rotates: the new key is added while the old one signs,
	// a checkpoint carries both signatures, the old key is retired.
	key2 := newLogTestKey(t, 2, logTestOrigin)
	at(7 * hour)
	t.Setenv(EnvLogPreviousSigningKey, f.key.skey)
	t.Setenv(EnvLogSigningKey, key2.skey)
	_, err = ChangeLogKeys(ctx, LogKeysAddLogKey, LogKeyReasonScheduled)
	require.NoError(t, err)
	sign(7*hour+60, 16)
	at(7*hour + 120)
	_, err = ChangeLogKeys(ctx, LogKeysRetireLogKey, "")
	require.NoError(t, err)
	t.Setenv(EnvLogPreviousSigningKey, "")
	sign(7*hour+180, 17)

	// k1 retires by uses and is revealed a day later; the next day's
	// anchor set anchors the checkpoint after the reveal.
	assert.Equal(t, 1, lifecycle(8*hour).Retired)
	assert.Equal(t, 1, lifecycle(8*hour+day).Revealed)
	sign(8*hour+day+60, 18)
	assert.Equal(t, AnchorSummary{Rekor: 1, OTSSubmitted: 3, AnchorEntries: 1}, anchorRun(8*hour+day+120))
	sign(8*hour+day+180, 19)
	exportedAt := f.now.Load()

	// The spec §13.1 evaluations. A method version registers the criteria;
	// lab evaluation runs of model-a under it use k2: honest runs that pass
	// (one with a KBF p below 0.05 and an L1 flag), one inconclusive with a
	// null p_audit, one aborted and one that sent nothing, and a substitute
	// run rejected on hard evidence. Their bundle, at the checkpoint after
	// the method entry, is imported here.
	criteria := map[string]string{
		"honest":               "result:REJECT",
		"honest/kbf":           "layer_p<=kbf:0.05",
		"honest/l1":            "flag:l1_mismatch|flag:l1_mixed_routing",
		"probe_aware":          "result:REJECT",
		"substitute_downgrade": "result:REJECT|hard:" + judge.HardL0Mismatch,
	}
	evalDef := CurrentMethodDefinition(nil)
	evalAudit := *evalDef.Suite.Audit
	evalAudit.Evaluation = criteria
	evalDef.Suite.Audit = &evalAudit
	at(8*hour + day + 240)
	evalMethod, err := ActivateMethod(evalDef, logTestNow+8*hour+day+240)
	require.NoError(t, err)
	for _, r := range []goldenLabRun{
		{scenario: "honest", start: 300, result: judge.ResultPass, p: new(0.42), probes: 2},
		{scenario: "honest", start: 360, result: judge.ResultPass, p: new(0.03), flags: `[{"name":"l1_mismatch","value":null}]`, probes: 2},
		{scenario: "honest", start: 420, result: judge.ResultInconclusive, probes: 2},
		{scenario: "honest", start: 480, result: judge.ResultInconclusive, stop: AuditStopAccountUnauthorized, probes: 2},
		{scenario: "honest", start: 540, stop: AuditStopModelUnavailable},
		{scenario: "substitute_downgrade", start: 600, result: judge.ResultReject, p: new(0.0004), flags: `[{"name":"usage_missing","value":1}]`,
			hard: []string{judge.HardL0Mismatch}, probes: 2},
	} {
		r.start += logTestNow + 8*hour + day
		createGoldenLabRun(t, evalMethod.Version, baseline.Id, k2.BatchId, r)
	}
	sign(8*hour+day+1200, 20)
	at(8*hour + day + 1260)
	sameOrigin, err := BuildEvalBundle(ctx, EvalBundleSpec{Model: "model-a", MethodVersion: evalMethod.Version, CheckpointSize: 20, CreatedAt: f.now.Load()})
	require.NoError(t, err)
	var sameOriginBundle EvalBundle
	require.NoError(t, common.Unmarshal(sameOrigin, &sameOriginBundle))
	counts := map[string][3]int{}
	for _, s := range sameOriginBundle.Scenarios {
		counts[s.Key] = [3]int{s.N, s.Detections, len(s.AbortedRunIDs)}
	}
	assert.Equal(t, map[string][3]int{"honest": {3, 0, 1}, "honest/kbf": {3, 1, 1}, "honest/l1": {3, 1, 1}, "probe_aware": {0, 0, 0},
		"substitute_downgrade": {1, 1, 0}}, counts)
	assert.Len(t, sameOriginBundle.UnsentRunIDs, 1)
	imported, err := ImportEvalBundle(ctx, sameOrigin)
	require.NoError(t, err)
	require.True(t, imported.Created)
	require.Len(t, imported.Entries, len(criteria))

	// A test-only lab log of another origin, in a second database, where
	// the same definition is method version v1: its bundle of two runs is
	// imported here under v2.
	golden := model.DB
	labDB, _ := openTestDatabase(t, "_lab")
	require.NoError(t, labDB.AutoMigrate(append(fpTestTables(), &model.Channel{}, &model.User{}, &model.Token{})...))
	model.DB = labDB
	t.Setenv(EnvLogSigningKey, newLogTestKey(t, 3, goldenLabOrigin).skey)
	at(8*hour + day + 1300)
	labMethod, err := ActivateMethod(evalDef, f.now.Load())
	require.NoError(t, err)
	labBatch, _, err := BuildBatch("model-a", labMethod.Version, kbfTestItems(t, 3))
	require.NoError(t, err)
	labData := testBaselineData(t, "model-a")
	labData["kbf"].(map[string]any)["batch_ids"] = []string{labBatch.BatchId}
	labBaseline := &model.FpBaseline{ModelKey: "model-a", SourceType: SourceTypeOfficial, MethodVersion: labMethod.Version, CapturedAt: f.now.Load(),
		Status: model.FpBaselineStatusActive, Data: model.LongText(testJSON(t, labData)), Calibration: model.LongText(testJSON(t, calibration)),
		LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, labBaseline))
	labBatch.BaselineId = labBaseline.Id
	require.NoError(t, model.CreateFpProbeBatch(model.DB, labBatch))
	at(8*hour + day + 1320)
	_, err = InitLog(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, lifecycle(8*hour+day+1380).Committed)
	sign(8*hour+day+1440, 4)
	for _, r := range []goldenLabRun{
		{scenario: "honest", start: 1500, result: judge.ResultPass, p: new(0.5), probes: 2},
		{scenario: "substitute_downgrade", start: 1560, result: judge.ResultReject, p: new(0.001), probes: 2},
	} {
		r.start += logTestNow + 8*hour + day
		createGoldenLabRun(t, labMethod.Version, labBaseline.Id, labBatch.BatchId, r)
	}
	crossOrigin, err := BuildEvalBundle(ctx, EvalBundleSpec{Model: "model-a", MethodVersion: labMethod.Version, CreatedAt: logTestNow + 8*hour + day + 1800})
	require.NoError(t, err)
	model.DB = golden
	t.Setenv(EnvLogSigningKey, key2.skey)
	require.Equal(t, [2]string{"v1", "v2"}, [2]string{labMethod.Version, evalMethod.Version})
	at(8*hour + day + 1860)
	imported, err = ImportEvalBundle(ctx, crossOrigin)
	require.NoError(t, err)
	require.True(t, imported.Created)
	require.Len(t, imported.Entries, len(criteria))
	sign(8*hour+day+1920, 30)

	// What the public endpoints serve.
	stored := requireLogConsistent(t)
	checkpoints, err := ListLogCheckpoints(0, 0)
	require.NoError(t, err)
	var sizes []int64
	var checkpointLines, inclusionLines, consistencyLines []any
	for _, c := range checkpoints {
		sizes = append(sizes, c.TreeSize)
		checkpointLines = append(checkpointLines, c)
	}
	require.Equal(t, []int64{5, 7, 15, 16, 17, 18, 19, 20, 30}, sizes)
	page, err := ListLogEntries(LogEntriesQuery{})
	require.NoError(t, err)
	require.Len(t, page.Entries, len(stored))
	var entryLines []any
	subjects := make([]string, len(stored))
	types := make([]string, len(stored))
	for i, e := range page.Entries {
		entryLines = append(entryLines, e)
		subjects[i], types[i] = stored[i].Subject, e.Type
	}
	assert.Equal(t, []string{"keys", "method", "baseline", "eval", "eval", "batch_commit", "batch_commit", "anchor", "audit", "audit", "audit",
		"state_change", "incident", "drift", "annotation", "keys", "keys", "batch_reveal", "anchor", "method",
		"eval", "eval", "eval", "eval", "eval", "eval", "eval", "eval", "eval", "eval"}, types)
	for i, size := range sizes {
		for index := range size {
			proof, err := GetInclusionProof(index, size)
			require.NoError(t, err)
			inclusionLines = append(inclusionLines, proof)
		}
		for _, newSize := range sizes[i+1:] {
			proof, err := GetConsistencyProof(size, newSize)
			require.NoError(t, err)
			consistencyLines = append(consistencyLines, proof)
		}
	}
	anchors, err := ListLogAnchors(0, 0, 0)
	require.NoError(t, err)
	var anchorLines []any
	for _, a := range anchors {
		anchorLines = append(anchorLines, a)
	}
	pubKeys, err := GetLogPubKeys()
	require.NoError(t, err)
	headers := map[string]string{}
	ots.set(func(o *fakeOTS) {
		for height, header := range o.headers["btc-a.example.test"] {
			headers[strconv.FormatUint(height, 10)] = hex.EncodeToString(header)
		}
	})
	require.Len(t, headers, 1)

	// Rekor grows; what it then serves for each anchored entry.
	var onlineLines []any
	rekor.mu.Lock()
	for i := range 3 {
		rekor.add([]byte(fmt.Sprintf(`{"later":%d}`, i)), exportedAt)
	}
	grown := int64(len(rekor.bodies))
	grownRoot, err := tlog.TreeHash(grown, rekor.reader())
	require.NoError(t, err)
	for _, a := range anchors {
		if a.Kind != model.FpAnchorKindRekor {
			continue
		}
		var receipt RekorReceipt
		require.NoError(t, common.Unmarshal(a.Receipt, &receipt))
		proof, err := tlog.ProveTree(grown, receipt.Inclusion.TreeSize, rekor.reader())
		require.NoError(t, err)
		online := goldenRekorOnline{UUID: receipt.UUID, EntryReplyB64: base64.StdEncoding.EncodeToString(rekor.entryReply(receipt.ShardLogIndex)),
			FirstSize: receipt.Inclusion.TreeSize, LastSize: grown}
		online.Proof.RootHash = hex.EncodeToString(grownRoot[:])
		online.Proof.Hashes = []string{}
		for _, h := range proof {
			online.Proof.Hashes = append(online.Proof.Hashes, hex.EncodeToString(h[:]))
		}
		onlineLines = append(onlineLines, online)
	}
	rekor.mu.Unlock()
	require.Len(t, onlineLines, 2)

	type goldenKey struct {
		VKey string `json:"vkey"`
		SKey string `json:"skey"`
	}
	fixture := goldenJSON(t, []goldenField{
		{name: "description", value: "Synthetic transparency log built from the service code by TestTransparencyLogGoldenFixture " +
			"(service/fingerprint) with test-only keys; regenerate with " + goldenUpdateEnv + "=1. Not a real log."},
		{name: "origin", value: logTestOrigin},
		{name: "test_only", value: map[string]any{
			"log_keys":     []goldenKey{{VKey: f.key.vkey, SKey: f.key.skey}, {VKey: key2.vkey, SKey: key2.skey}},
			"rekor_log_id": rekor.logID,
			"rekor_url":    anchorTestRekorURL,
			"btc_sources":  []string{"https://btc-a.example.test/api", "https://btc-b.example.test/api"},
			"exported_at":  exportedAt,
		}},
		{name: "checkpoints", lines: checkpointLines},
		{name: "subjects", value: subjects},
		{name: "entries", lines: entryLines},
		{name: "inclusion_proofs", lines: inclusionLines},
		{name: "consistency_proofs", lines: consistencyLines},
		{name: "anchors", lines: anchorLines},
		{name: "pubkeys", value: pubKeys},
		{name: "btc_headers", value: headers},
		{name: "rekor_online", lines: onlineLines},
	})
	compareGolden(t, goldenLogFixture, fixture)
	compareGolden(t, goldenSameOriginBundle, sameOrigin)
	compareGolden(t, goldenCrossOriginBundle, crossOrigin)

	type cpVector struct {
		K  int     `json:"k"`
		N  int     `json:"n"`
		Lo float64 `json:"lo"`
		Hi float64 `json:"hi"`
	}
	var vectorLines []any
	for _, kn := range [][2]int{{0, 0}, {0, 1}, {1, 1}, {0, 10}, {1, 10}, {5, 10}, {9, 10}, {10, 10}, {17, 23}, {0, 50}, {50, 100},
		{97, 100}, {1, 200}, {3, 1000}, {999, 1000}, {12345, 100000}} {
		lo, hi := stats.ClopperPearson(kn[0], kn[1], 0.95)
		vectorLines = append(vectorLines, cpVector{K: kn[0], N: kn[1], Lo: lo, Hi: hi})
	}
	compareGolden(t, goldenCPVectors, goldenJSON(t, []goldenField{
		{name: "description", value: "95% two-sided Clopper-Pearson intervals of stats.ClopperPearson, written by TestTransparencyLogGoldenFixture; " +
			"regenerate with " + goldenUpdateEnv + "=1."},
		{name: "vectors", lines: vectorLines},
	}))
}

// fpTestActiveGroup is the stored ActiveGroup of an active audit account of
// group: the model layer keeps the hex SHA-256 of the group there, so a
// fixture written straight to the table must store it the same way.
func fpTestActiveGroup(group string) *string {
	sum := sha256.Sum256([]byte(group))
	hash := hex.EncodeToString(sum[:])
	return &hash
}

// TestEvalHarness checks the spec §13.1 evaluation harness (dr §26, §21
// item 17). SummarizeEvalScenario: the runs of the key's tag only (a label
// is part of the tag), an aborted run listed and not counted, each
// criterion event (a layer_p<= event on an advisory LINEUP p too, never on
// a null p or a layer without a p), p_audit ascending without nulls, the
// interval of stats.ClopperPearson and (0, 1) for N 0, and its refusals.
// Lab evaluation runs, on the configured database: StartEvalRuns refuses on
// a production instance, out-of-range options, an aspect or unknown
// scenario, an unknown target and a scenario without a key, and creates
// nothing then; a run stores its options and a 53-byte trigger_ref; gate 0
// refuses it before the lab's own log exists; runs that do not count batch
// uses leave them unchanged and send through the scenario group's account,
// a counting run spends one use of each batch it drew, and no run is
// logged as an audit; BuildEvalBundle over them gives the summaries
// SummarizeEvalScenario gives, with an unsent run and an aborted run. At
// its start a run is refused once a newer method version drops its key
// (eval_key_missing) and on an instance without a lab origin (not_lab).
func TestEvalHarness(t *testing.T) {
	p := func(x float64) *float64 { return &x }
	layer := func(name string, value *float64) AuditLayer {
		role := AuditModeScored
		if name == LayerLineup {
			role = AuditModeAdvisory
		}
		return AuditLayer{Layer: name, Role: role, P: value, Valid: value != nil}
	}
	audit := func(id int64, result string, pAudit *float64, layers ...AuditLayer) AuditBody {
		return AuditBody{RunID: id, Result: result, PAudit: pAudit, Layers: layers, HardEvidence: []string{}, PurityFlags: []PurityFlag{}}
	}
	reject := audit(1, judge.ResultReject, p(0.001), layer(LayerKBF, p(0.0005)), layer(LayerLineup, nil))
	reject.HardEvidence = []string{"l1_mismatch"}
	reject.PurityFlags = []PurityFlag{{Flag: "usage_missing"}}
	aborted := audit(2, judge.ResultInconclusive, nil, layer(LayerLineup, p(0.01)))
	aborted.AbortReason = AuditStopAccountUnauthorized
	pass := audit(3, judge.ResultPass, p(0.4), layer(LayerKBF, p(0.2)), layer(LayerFC, p(0.7)), layer(LayerLineup, p(0.03)))
	unscored := audit(5, judge.ResultInconclusive, nil, layer(LayerFC, nil))
	unscored.PurityFlags = []PurityFlag{{Flag: "hidden_prompt", Value: 1.0}}
	runs := []EvalBundleRun{
		{Scenario: "honest", Audit: pass},
		{Scenario: "honest", Audit: unscored},
		{Scenario: "substitute_downgrade-flash", Audit: audit(4, judge.ResultReject, p(0.0001))},
		{Scenario: "honest", Audit: reject},
		{Scenario: "honest-b", Audit: audit(6, judge.ResultReject, p(0.002))},
		{Scenario: "honest", Audit: aborted},
	}
	honestIDs := []int64{1, 3, 5}
	for _, row := range []struct {
		key, criterion string
		detections     int
		runIDs         []int64
		pValues        []float64
	}{
		{"honest", "result:REJECT", 1, honestIDs, []float64{0.001, 0.4}},
		{"honest/pass", "result:PASS|result:INCONCLUSIVE", 2, honestIDs, []float64{0.001, 0.4}},
		{"honest/l1", "hard:l1_mismatch", 1, honestIDs, []float64{0.001, 0.4}},
		{"honest/usage", "flag:usage_missing|flag:hidden_prompt", 2, honestIDs, []float64{0.001, 0.4}},
		{"honest/kbf", "layer_p<=kbf:0.2", 2, honestIDs, []float64{0.001, 0.4}},
		{"honest/lineup", "layer_p<=lineup:0.05", 1, honestIDs, []float64{0.001, 0.4}},
		{"honest/fc", "layer_p<=fc:0.5", 0, honestIDs, []float64{0.001, 0.4}},
		{"honest-b", "result:REJECT", 1, []int64{6}, []float64{0.002}},
		{"substitute_downgrade-flash", "result:REJECT", 1, []int64{4}, []float64{0.0001}},
		{"substitute_downgrade", "result:REJECT", 0, []int64{}, []float64{}},
	} {
		got, err := SummarizeEvalScenario(row.key, row.criterion, runs)
		require.NoError(t, err, row.key)
		aborted := []int64{}
		if row.key == "honest" || strings.HasPrefix(row.key, "honest/") {
			aborted = []int64{2}
		}
		lo, hi := stats.ClopperPearson(row.detections, len(row.runIDs), 0.95)
		assert.Equal(t, EvalBundleScenario{Key: row.key, Criterion: row.criterion, N: len(row.runIDs), Detections: row.detections,
			CILo: lo, CIHi: hi, PValues: row.pValues, RunIDs: row.runIDs, AbortedRunIDs: aborted}, got, row.key)
	}
	empty, err := SummarizeEvalScenario("probe_aware", "result:REJECT", nil)
	require.NoError(t, err)
	assert.Equal(t, EvalBundleScenario{Key: "probe_aware", Criterion: "result:REJECT", CILo: 0, CIHi: 1,
		PValues: []float64{}, RunIDs: []int64{}, AbortedRunIDs: []int64{}}, empty, "N 0 gives (0, 1) and empty lists")
	var message *common.Message
	for _, key := range []string{"sentinel", "honest/", "Honest"} {
		_, err := SummarizeEvalScenario(key, "result:REJECT", runs)
		require.ErrorAs(t, err, &message, key)
		assert.Equal(t, [2]any{"Evaluation scenario {{scenario}} is not valid", key}, [2]any{message.Key, message.Params["scenario"]})
	}
	_, err = SummarizeEvalScenario("honest", "layer_p<=l0:0.5", runs)
	assert.ErrorContains(t, err, "evaluation criterion")
	_, err = SummarizeEvalScenario("honest", "result:REJECT", append(slices.Clone(runs), EvalBundleRun{Scenario: "honest", Audit: pass}))
	assert.ErrorContains(t, err, "evaluation run 3 appears twice")
	// Match takes a p only from the layers ParseEvalCriterion accepts.
	l1 := audit(9, judge.ResultPass, p(0.5), AuditLayer{Layer: LayerL1, Role: AuditModeFlagOnly, P: p(0), Valid: true})
	assert.False(t, EvalCriterion{Events: []EvalEvent{{Kind: EvalEventLayerP, Name: LayerL1, MaxP: 1}}}.Match(l1))
	assert.True(t, EvalCriterion{Events: []EvalEvent{{Kind: EvalEventLayerP, Name: LayerKBF, MaxP: 0.2}}}.Match(pass))

	longTag := "probe_aware-" + strings.Repeat("v", 36)
	evaluation := map[string]string{
		"honest":               "result:REJECT",
		"honest/lineup":        "layer_p<=lineup:1",
		"probe_aware":          "result:REJECT",
		longTag:                "result:REJECT",
		"substitute_downgrade": "result:REJECT",
	}
	rt := newAuditRunTestWith(t, func(def *MethodDefinition) {
		audit := *def.Suite.Audit
		audit.Evaluation = evaluation
		def.Suite.Audit = &audit
	}, false)
	ctx := context.Background()
	runCount := func() int64 {
		t.Helper()
		var n int64
		require.NoError(t, model.DB.Model(&model.FpRun{}).Count(&n).Error)
		return n
	}
	_, err = StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest"}, 1, 0)
	require.ErrorIs(t, err, ErrEvalRunsNeedLab)
	lab := *configuredDeps.Load()
	lab.E2ELabOrigin = "http://lab.example.test:3000"
	Configure(lab)
	honestOpts := AuditRunOptions{Scenario: "honest"}
	withOpts := func(edit func(o *AuditRunOptions)) AuditRunOptions {
		o := honestOpts
		edit(&o)
		return o
	}
	rangeKey := "Field {{field}} must be between {{min}} and {{max}}"
	invalidKey := "Invalid parameters"
	scenarioKey := "Evaluation scenario {{scenario}} is not valid"
	for _, row := range []struct {
		opts    AuditRunOptions
		count   int
		spacing int64
		target  int64
		key     string
		params  map[string]any
	}{
		{honestOpts, 0, 0, rt.target.Id, rangeKey, map[string]any{"field": "count", "min": int64(1), "max": int64(200)}},
		{honestOpts, 201, 0, rt.target.Id, rangeKey, map[string]any{"field": "count", "min": int64(1), "max": int64(200)}},
		{honestOpts, 1, -1, rt.target.Id, rangeKey, map[string]any{"field": "spacing_seconds", "min": int64(0), "max": int64(86400)}},
		{honestOpts, 1, 86401, rt.target.Id, rangeKey, map[string]any{"field": "spacing_seconds", "min": int64(0), "max": int64(86400)}},
		{withOpts(func(o *AuditRunOptions) { o.WindowSeconds = 599 }), 1, 0, rt.target.Id, rangeKey,
			map[string]any{"field": "window_seconds", "min": int64(600), "max": int64(86400)}},
		{withOpts(func(o *AuditRunOptions) { o.WindowSeconds = 86401 }), 1, 0, rt.target.Id, rangeKey,
			map[string]any{"field": "window_seconds", "min": int64(600), "max": int64(86400)}},
		{withOpts(func(o *AuditRunOptions) { o.AuditGroup = strings.Repeat("g", 65) }), 1, 0, rt.target.Id, invalidKey, nil},
		{withOpts(func(o *AuditRunOptions) { o.AuditGroup = "eval\nhonest" }), 1, 0, rt.target.Id, invalidKey, nil},
		{withOpts(func(o *AuditRunOptions) { o.Fillers = 1 }), 1, 0, rt.target.Id, rangeKey, map[string]any{"field": "fillers", "min": int64(0), "max": int64(0)}},
		{AuditRunOptions{Scenario: "honest/lineup"}, 1, 0, rt.target.Id, scenarioKey, map[string]any{"scenario": "honest/lineup"}},
		{AuditRunOptions{Scenario: "sentinel"}, 1, 0, rt.target.Id, scenarioKey, map[string]any{"scenario": "sentinel"}},
		{AuditRunOptions{}, 1, 0, rt.target.Id, scenarioKey, map[string]any{"scenario": ""}},
		{honestOpts, 1, 0, 999, errAuditTargetNotFound, map[string]any{"id": int64(999)}},
		{AuditRunOptions{Scenario: "mix_0.3"}, 1, 0, rt.target.Id, "The active method version has no evaluation criterion for scenario {{scenario}}",
			map[string]any{"scenario": "mix_0.3"}},
	} {
		_, err := StartEvalRuns(row.target, row.opts, row.count, row.spacing)
		require.ErrorAs(t, err, &message, "%+v", row)
		assert.Equal(t, row.key, message.Key, "%+v", row)
		assert.Equal(t, row.params, message.Params, "%+v", row)
	}
	assert.Zero(t, runCount(), "a refused request creates no run")

	// The run stores its options; gate 0 refuses it before the lab's own
	// log exists.
	now := rt.log.now.Load()
	ids, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: longTag, WindowSeconds: 600}, 1, 0)
	require.NoError(t, err)
	require.Len(t, ids, 1)
	early := rt.run(t, ids[0])
	assert.Equal(t, [8]any{model.FpRunKindE2E, model.FpPathE2E, "model-a", rt.target.Id, model.FpRunStatusPending, now + 60, model.FpTriggerEval, model.FpLogIndexNone},
		[8]any{early.Kind, early.Path, early.ModelKey, early.AuditTargetId, early.Status, early.ScheduledAt, early.TriggerKind, early.LogIndex})
	assert.Equal(t, "eval:"+longTag, early.TriggerRef)
	assert.Len(t, early.TriggerRef, 53)
	assert.JSONEq(t, `{"eval":{"scenario":"`+longTag+`","window_seconds":600,"count_batch_use":false}}`, early.Progress)
	out, err := StartAuditRun(ctx, early.Id, now+60)
	require.NoError(t, err)
	assert.Equal(t, StartOutcome{Cancelled: true, Reason: AuditGateLogNotReady}, out)
	rt.openLog(t)

	// Honest runs through the scenario group's account, without a use.
	scenarioGroup := "eval_honest"
	require.NoError(t, model.DB.Create(&model.FpAuditAccount{UserId: 11, TokenId: 12, AccountGroup: scenarioGroup, TokenGroup: scenarioGroup,
		ActiveGroup: fpTestActiveGroup(scenarioGroup), Status: model.FpAuditAccountStatusActive}).Error)
	uses := batchUses(t)
	honest, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest", AuditGroup: scenarioGroup, WindowSeconds: 1200}, 2, 600)
	require.NoError(t, err)
	require.Len(t, honest, 2)
	assert.Equal(t, rt.run(t, honest[0]).ScheduledAt+600, rt.run(t, honest[1]).ScheduledAt)
	for _, id := range honest {
		rt.runToEnd(t, model.FpRunKindE2E, id)
	}
	assert.Equal(t, uses, batchUses(t), "evaluation runs that do not count uses leave them unchanged")
	for _, id := range honest {
		run := rt.run(t, id)
		assert.Equal(t, [6]any{model.FpRunStatusSucceeded, judge.ResultPass, model.FpNetworkPolicyLab, 11, rt.version, model.FpLogIndexNone},
			[6]any{run.Status, run.Result, run.NetworkPolicy, run.UserId, run.MethodVersion, run.LogIndex})
		assert.Empty(t, auditEntries(t, id), "a lab run is never logged as an audit")
	}

	// A substitute run that counts uses, through the target's account.
	rt.site.substitute = true
	substitute, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "substitute_downgrade", CountBatchUse: true}, 1, 0)
	require.NoError(t, err)
	uses = batchUses(t)
	rt.runToEnd(t, model.FpRunKindE2E, substitute[0])
	run := rt.run(t, substitute[0])
	assert.Equal(t, [3]any{model.FpRunStatusSucceeded, judge.ResultReject, 7}, [3]any{run.Status, run.Result, run.UserId})
	var drawn []string
	require.NoError(t, common.UnmarshalJsonStr(string(run.BatchIds), &drawn))
	require.Len(t, drawn, 3)
	for _, id := range drawn {
		uses[id]++
	}
	assert.Equal(t, uses, batchUses(t), "one use of each batch the counting run drew")

	// A run the model list stops before any probe, and one a 401 aborts.
	rt.site.substitute = false
	rt.site.models = []string{"public-b"}
	unsent, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest", AuditGroup: scenarioGroup}, 1, 0)
	require.NoError(t, err)
	rt.runToEnd(t, model.FpRunKindE2E, unsent[0])
	run = rt.run(t, unsent[0])
	assert.Equal(t, [3]any{model.FpNetworkPolicyLab, 0, true}, [3]any{run.NetworkPolicy, run.ProbesSent, finished(run)})
	rt.site.models = []string{"public-a", "public-b"}
	rt.site.failAfter = rt.site.calls.Load() + 12
	stopped, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest", AuditGroup: scenarioGroup}, 1, 0)
	require.NoError(t, err)
	rt.runToEnd(t, model.FpRunKindE2E, stopped[0])
	run = rt.run(t, stopped[0])
	assert.Equal(t, [2]any{model.FpRunStatusFailed, AuditStopAccountUnauthorized}, [2]any{run.Status, run.DecisionReason})
	assert.Positive(t, run.ProbesSent)

	_, err = SignCheckpoint(ctx)
	require.NoError(t, err)
	body, err := BuildEvalBundle(ctx, EvalBundleSpec{Model: "model-a", MethodVersion: rt.version})
	require.NoError(t, err)
	var bundle EvalBundle
	require.NoError(t, common.Unmarshal(body, &bundle))
	assert.Equal(t, [4]any{EvalBundleSchemaV1, EvalEnvironmentLab, logTestOrigin, rt.log.key.vkey},
		[4]any{bundle.Schema, bundle.Environment, bundle.Source.Origin, bundle.Source.VKey})
	assert.Equal(t, unsent, bundle.UnsentRunIDs)
	var runIDs, tags []any
	for _, r := range bundle.Runs {
		runIDs = append(runIDs, r.Audit.RunID)
		tags = append(tags, r.Scenario)
		assert.Equal(t, [5]any{model.FpRunKindE2E, model.FpNetworkPolicyLab, model.FpTriggerEval, rt.version, 3},
			[5]any{r.Audit.Kind, r.Audit.NetworkPolicy, r.Audit.TriggerKind, r.Audit.MethodVersion, len(r.Audit.Batches)})
	}
	assert.Equal(t, []any{honest[0], honest[1], substitute[0], stopped[0]}, runIDs)
	assert.Equal(t, []any{"honest", "honest", "substitute_downgrade", "honest"}, tags)
	summaries := map[string]EvalBundleScenario{}
	var keys []string
	for _, s := range bundle.Scenarios {
		want, err := SummarizeEvalScenario(s.Key, s.Criterion, bundle.Runs)
		require.NoError(t, err)
		assert.Equal(t, want, s, "the bundle carries the counting rule's summary of %s", s.Key)
		summaries[s.Key] = s
		keys = append(keys, s.Key)
	}
	assert.Equal(t, slices.Sorted(maps.Keys(evaluation)), keys, "every key, by key")
	type counts struct {
		n, detections int
		runs, aborted []int64
	}
	for key, want := range map[string]counts{
		"honest":               {2, 0, honest, []int64{stopped[0]}},
		"honest/lineup":        {2, 2, honest, []int64{stopped[0]}},
		"substitute_downgrade": {1, 1, substitute, []int64{}},
		"probe_aware":          {0, 0, []int64{}, []int64{}},
		longTag:                {0, 0, []int64{}, []int64{}},
	} {
		s := summaries[key]
		assert.Equal(t, want, counts{s.N, s.Detections, s.RunIDs, s.AbortedRunIDs}, key)
		assert.Len(t, s.PValues, s.N, key)
	}

	// At its start, a pending run whose scenario lost its key to a newer
	// method version is refused (eval_key_missing), and so is an evaluation
	// run on an instance without a lab origin (not_lab); neither counts a
	// use although both would.
	keyLost, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "probe_aware", CountBatchUse: true}, 1, 0)
	require.NoError(t, err)
	notLab, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest", CountBatchUse: true}, 1, 0)
	require.NoError(t, err)
	stored, err := model.GetFpMethodVersion(rt.version)
	require.NoError(t, err)
	narrowed, err := LoadMethodDefinition(stored)
	require.NoError(t, err)
	narrowedAudit := *narrowed.Suite.Audit
	narrowedAudit.Evaluation = maps.Clone(evaluation)
	delete(narrowedAudit.Evaluation, "probe_aware")
	narrowed.Suite.Audit = &narrowedAudit
	_, err = ActivateMethod(narrowed, rt.log.now.Load())
	require.NoError(t, err)
	production := lab
	production.E2ELabOrigin = ""
	uses = batchUses(t)
	for _, c := range []struct {
		id     int64
		reason string
		deps   Deps
	}{
		{keyLost[0], AuditGateEvalKeyMissing, lab},
		{notLab[0], AuditGateNotLab, production},
	} {
		Configure(c.deps)
		out, err := StartAuditRun(ctx, c.id, rt.run(t, c.id).ScheduledAt)
		Configure(lab)
		require.NoError(t, err)
		assert.Equal(t, StartOutcome{Cancelled: true, Reason: c.reason}, out)
		run := rt.run(t, c.id)
		assert.Equal(t, [2]string{model.FpRunStatusCancelled, c.reason}, [2]string{run.Status, run.DecisionReason})
	}
	assert.Equal(t, uses, batchUses(t), "a refused evaluation run counts no use")
}

// TestEvalBundleImport checks the lab evidence bundle (dt §3.10.3-§3.10.4,
// §13.2) on the configured database. The fp-eval-criterion/v1 grammar
// gives the parsed events and refuses malformed events. The export refuses
// a version without criteria, a version without a run, while an evaluation
// run is pending or running, before a checkpoint covers every cited entry
// and for a checkpoint that does not exist; two exports of one spec are
// byte-identical and carry every key.
// The same-origin import logs one eval entry per key under the bundle's
// subject with its fp_eval_results row and log index; two concurrent
// imports log it once and a later one answers created false. Refused
// imports write nothing: 16 MiB + 1 byte, non-canonical bytes, an unknown
// member inside a run, a run removed and the bundle re-summarized, a
// criterion that differs from the method, a run started before the method
// entry, a batch committed after a run's start. A cross-origin import into
// a second database is refused before its log exists, while no logged
// method has the evaluated definition, with an altered proof and without
// runs, and is accepted under the target's own version name, with the
// baseline mapped and the source recorded.
func TestEvalBundleImport(t *testing.T) {
	for _, row := range []struct {
		text   string
		events []EvalEvent
	}{
		{"result:REJECT", []EvalEvent{{Kind: EvalEventResult, Name: judge.ResultReject}}},
		{"result:PASS|result:INCONCLUSIVE", []EvalEvent{{Kind: EvalEventResult, Name: judge.ResultPass}, {Kind: EvalEventResult, Name: judge.ResultInconclusive}}},
		{"hard:L1_mismatch", []EvalEvent{{Kind: EvalEventHard, Name: "L1_mismatch"}}},
		{"flag:usage_missing|flag:hidden_prompt", []EvalEvent{{Kind: EvalEventFlag, Name: "usage_missing"}, {Kind: EvalEventFlag, Name: "hidden_prompt"}}},
		{"layer_p<=kbf:0.01|layer_p<=fc:1|layer_p<=lineup:1e-3", []EvalEvent{
			{Kind: EvalEventLayerP, Name: LayerKBF, MaxP: 0.01}, {Kind: EvalEventLayerP, Name: LayerFC, MaxP: 1}, {Kind: EvalEventLayerP, Name: LayerLineup, MaxP: 0.001}}},
	} {
		got, err := ParseEvalCriterion(row.text)
		require.NoError(t, err, row.text)
		assert.Equal(t, EvalCriterion{Events: row.events}, got, row.text)
	}
	for _, text := range []string{"result:", "hard:", "flag:", "unknown:x", "result:REJECT|", "|flag:x", "result:REJECT\t",
		"layer_p<=kbf", "layer_p<=kbf:abc", "layer_p<=kbf:NaN", "layer_p<=fc:-0.5", "layer_p<=l0:0.5"} {
		_, err := ParseEvalCriterion(text)
		assert.ErrorContains(t, err, "evaluation criterion", text)
	}

	// The criteria are registered by a method version activated after the
	// batches were committed, so its entry is later than every commit.
	rt := newAuditRunTest(t)
	ctx := context.Background()
	messageKey := func(err error) string {
		t.Helper()
		var message *common.Message
		require.ErrorAs(t, err, &message)
		return message.Key
	}
	_, err := BuildEvalBundle(ctx, EvalBundleSpec{Model: "model-a", MethodVersion: rt.version})
	assert.Equal(t, "Method version {{version}} registers no evaluation criteria", messageKey(err))
	plain, err := model.GetFpMethodVersion(rt.version)
	require.NoError(t, err)
	sourceDef, err := LoadMethodDefinition(plain)
	require.NoError(t, err)
	audit := *sourceDef.Suite.Audit
	audit.Evaluation = map[string]string{
		"honest":              "result:REJECT",
		"honest/l1":           "flag:l1_mismatch|flag:l1_mixed_routing",
		"mix_sticky":          "result:REJECT",
		"substitute_adjacent": "result:REJECT",
	}
	sourceDef.Suite.Audit = &audit
	rt.log.now.Add(600)
	evalVersion, err := ActivateMethod(sourceDef, rt.log.now.Load())
	require.NoError(t, err)
	lab := *configuredDeps.Load()
	lab.E2ELabOrigin = "http://lab.example.test:3000"
	Configure(lab)
	spec := EvalBundleSpec{Model: "model-a", MethodVersion: evalVersion.Version}
	_, err = BuildEvalBundle(ctx, spec)
	assert.Equal(t, "No finished evaluation runs for model {{model}} under method version {{version}}", messageKey(err))

	// The export waits for the evaluation runs of the model: a pending run
	// takes its version only when it starts.
	unfinished := "The evaluation still has unfinished runs"
	honest, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest"}, 1, 0)
	require.NoError(t, err)
	_, err = BuildEvalBundle(ctx, spec)
	assert.Equal(t, unfinished, messageKey(err))
	rt.log.now.Add(60)
	rt.tick(t, model.FpRunKindE2E)
	require.Equal(t, model.FpRunStatusRunning, rt.run(t, honest[0]).Status)
	_, err = BuildEvalBundle(ctx, spec)
	assert.Equal(t, unfinished, messageKey(err))
	rt.runToEnd(t, model.FpRunKindE2E, honest[0])
	rt.site.substitute = true
	substitute, err := StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "substitute_adjacent"}, 1, 0)
	require.NoError(t, err)
	rt.runToEnd(t, model.FpRunKindE2E, substitute[0])
	require.Equal(t, [2]string{judge.ResultPass, judge.ResultReject}, [2]string{rt.run(t, honest[0]).Result, rt.run(t, substitute[0]).Result})

	// A LINEUP batch reviewed and committed after the runs started.
	row, _, err := BuildBatch("model-a", rt.version, lineupTestSessions(6))
	require.NoError(t, err)
	row.BaselineId, row.ReviewedAt = rt.baseline.Id, rt.log.now.Load()
	require.NoError(t, model.CreateFpProbeBatch(model.DB, row))
	lifecycle, err := RunBatchLifecycle(ctx, rt.log.now.Load())
	require.NoError(t, err)
	require.Equal(t, 1, lifecycle.Committed)
	late, err := model.GetFpProbeBatchByBatchID(row.BatchId)
	require.NoError(t, err)

	_, err = BuildEvalBundle(ctx, spec)
	assert.Equal(t, "Wait for the next transparency log checkpoint", messageKey(err), "the genesis checkpoint does not cover the batch commits")
	_, err = SignCheckpoint(ctx)
	require.NoError(t, err)
	checkpoint, err := model.GetLatestFpCheckpoint()
	require.NoError(t, err)
	_, err = BuildEvalBundle(ctx, EvalBundleSpec{Model: "model-a", MethodVersion: evalVersion.Version, CheckpointSize: checkpoint.TreeSize + 7})
	assert.Equal(t, "Checkpoint {{size}} was not found", messageKey(err))
	spec.CreatedAt = rt.log.now.Load()
	body, err := BuildEvalBundle(ctx, spec)
	require.NoError(t, err)
	again, err := BuildEvalBundle(ctx, EvalBundleSpec{Model: "model-a", MethodVersion: evalVersion.Version, CheckpointSize: checkpoint.TreeSize, CreatedAt: spec.CreatedAt})
	require.NoError(t, err)
	assert.Equal(t, body, again, "two exports of one spec are byte-identical")
	decode := func(data []byte) EvalBundle {
		t.Helper()
		var b EvalBundle
		require.NoError(t, common.Unmarshal(data, &b))
		return b
	}
	bundle := decode(body)
	var keys []string
	for _, s := range bundle.Scenarios {
		keys = append(keys, s.Key)
	}
	assert.Equal(t, []string{"honest", "honest/l1", "mix_sticky", "substitute_adjacent"}, keys)
	assert.Equal(t, [4]int{1, 1, 0, 1}, [4]int{bundle.Scenarios[0].N, bundle.Scenarios[1].N, bundle.Scenarios[2].N, bundle.Scenarios[3].N})
	assert.Equal(t, [4]int{0, 0, 0, 1}, [4]int{bundle.Scenarios[0].Detections, bundle.Scenarios[1].Detections, bundle.Scenarios[2].Detections, bundle.Scenarios[3].Detections})
	assert.Equal(t, [2]float64{0, 1}, [2]float64{bundle.Scenarios[2].CILo, bundle.Scenarios[2].CIHi}, "a key without runs is published with N 0")
	require.Len(t, bundle.Runs, 2)
	var method EvalBundleEntry
	var methodEnvelope struct {
		Type LogEntryType `json:"type"`
		Time int64        `json:"time"`
	}
	for _, e := range bundle.Source.Entries {
		require.NoError(t, common.UnmarshalJsonStr(e.CanonicalJSON, &methodEnvelope))
		if methodEnvelope.Type == LogEntryMethod {
			method = e
			break
		}
	}
	require.Equal(t, LogEntryMethod, methodEnvelope.Type)
	require.Equal(t, bundle.Runs[0].Audit.MethodLogIndex, method.Index)
	baselineIndex := bundle.Runs[0].Audit.BaselineLogIndex

	// Refusals write nothing.
	evalRows := func() int {
		t.Helper()
		rows, err := model.ListFpEvalResults(0)
		require.NoError(t, err)
		return len(rows)
	}
	refusedImport := func(data []byte, key string) *common.Message {
		t.Helper()
		size, _, err := LogTreeHead()
		require.NoError(t, err)
		rows := evalRows()
		_, err = ImportEvalBundle(ctx, data)
		var message *common.Message
		require.ErrorAs(t, err, &message)
		assert.Equal(t, key, message.Key)
		after, _, err := LogTreeHead()
		require.NoError(t, err)
		assert.Equal(t, [2]int{int(size), rows}, [2]int{int(after), evalRows()}, "a refused import writes nothing")
		return message
	}
	resummarize := func(b *EvalBundle) {
		for i, s := range b.Scenarios {
			summary, err := SummarizeEvalScenario(s.Key, s.Criterion, b.Runs)
			require.NoError(t, err)
			b.Scenarios[i] = summary
		}
	}
	mutate := func(edit func(b *EvalBundle)) []byte {
		t.Helper()
		b := decode(body)
		edit(&b)
		data, err := CanonicalJSON(b)
		require.NoError(t, err)
		return data
	}
	entryAt := func(index, size int64) EvalBundleEntry {
		t.Helper()
		entry, err := model.GetFpLogEntry(index)
		require.NoError(t, err)
		proof, err := ProveInclusion(index, size)
		require.NoError(t, err)
		hashes := make([]string, len(proof))
		for i, h := range proof {
			hashes[i] = hex.EncodeToString(h[:])
		}
		return EvalBundleEntry{Index: index, CanonicalJSON: string(entry.CanonicalJSON), Proof: hashes}
	}
	refusedImport(bytes.Repeat([]byte(" "), EvalBundleMaxBytes+1), "The evaluation bundle is too large")
	form := "The evaluation bundle is not canonical JSON of schema fp-eval-bundle/v1"
	refusedImport(bytes.Replace(body, []byte(`{"`), []byte(`{ "`), 1), form)
	var members map[string]any
	require.NoError(t, common.Unmarshal(body, &members))
	members["runs"].([]any)[0].(map[string]any)["audit"].(map[string]any)["operator_note"] = "unknown"
	withUnknown, err := CanonicalJSON(members)
	require.NoError(t, err)
	refusedImport(withUnknown, form)
	refusedImport(mutate(func(b *EvalBundle) {
		b.Runs = b.Runs[:1]
		resummarize(b)
	}), "The evaluation bundle does not match the evaluation runs of this instance")
	refusedImport(mutate(func(b *EvalBundle) { b.Scenarios[3].Detections = 0 }), "The evaluation bundle's summaries do not match its runs")
	message := refusedImport(mutate(func(b *EvalBundle) {
		b.Scenarios[0].Criterion = "result:PASS"
		resummarize(b)
	}), "The evaluation bundle's criteria differ from those of method version {{version}}")
	assert.Equal(t, evalVersion.Version, message.Params["version"])
	runRules := "Evaluation run {{id}} breaks the import rules"
	message = refusedImport(mutate(func(b *EvalBundle) { b.Runs[0].Audit.StartedAt = methodEnvelope.Time - 1 }), runRules)
	assert.Equal(t, honest[0], message.Params["id"], "the criterion must be public before the run")
	message = refusedImport(mutate(func(b *EvalBundle) {
		for i, ref := range b.Runs[0].Audit.Batches {
			if ref.Layer == LayerLineup {
				b.Runs[0].Audit.Batches[i] = AuditBatchRef{BatchID: late.BatchId, Layer: LayerLineup, CommitLogIndex: late.CommitLogIndex}
			}
		}
		b.Source.Entries = append(b.Source.Entries, entryAt(late.CommitLogIndex, checkpoint.TreeSize))
		slices.SortFunc(b.Source.Entries, func(x, y EvalBundleEntry) int { return cmp.Compare(x.Index, y.Index) })
	}), runRules)
	assert.Equal(t, honest[0], message.Params["id"], "a batch must be committed before the run uses it")

	// Same origin: two concurrent imports log the bundle once.
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	results := make([]EvalImportResult, 2)
	errs := make([]error, 2)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-release
			results[i], errs[i] = ImportEvalBundle(ctx, body)
		})
	}
	close(release)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.ElementsMatch(t, []bool{true, false}, []bool{results[0].Created, results[1].Created})
	assert.Equal(t, results[0].Entries, results[1].Entries)
	assert.Equal(t, [2]string{sha, sha}, [2]string{results[0].DataSHA256, results[1].DataSHA256})
	ref := &EvalBundleRef{SourceOrigin: logTestOrigin, SourceVKey: rt.log.key.vkey, SourceCheckpointSize: checkpoint.TreeSize,
		SourceCheckpointRoot: checkpoint.RootHash, SourceMethodVersion: evalVersion.Version, SourceMethodLogIndex: method.Index,
		SourceBaselineLogIndexes: []int64{baselineIndex}}
	requireImported := func(result EvalImportResult, version string, methodIndex, baselineLogIndex, baselineID int64) {
		t.Helper()
		require.Len(t, result.Entries, len(bundle.Scenarios))
		for i, e := range result.Entries {
			s := bundle.Scenarios[i]
			assert.Equal(t, s.Key, e.Scenario)
			entry, err := model.GetFpLogEntry(e.LogIndex)
			require.NoError(t, err)
			assert.Equal(t, [3]string{string(LogEntryEval), "bundle:" + sha, "model-a"}, [3]string{entry.Type, entry.Subject, entry.ModelKey})
			assert.Equal(t, EvalBody{EvalID: e.EvalID, Model: "model-a", MethodVersion: version, MethodLogIndex: methodIndex, BaselineLogIndex: baselineLogIndex,
				Source: EvalSourceE2EEvaluation, Environment: EvalEnvironmentLab, Scenario: s.Key, Criterion: s.Criterion, N: s.N, Detections: s.Detections,
				CILo: s.CILo, CIHi: s.CIHi, PValues: s.PValues, DataSHA256: sha, Bundle: ref}, logEntryBody[EvalBody](t, *entry))
			stored, err := model.GetFpEvalResult(e.EvalID)
			require.NoError(t, err)
			require.NotNil(t, stored)
			assert.Equal(t, [6]any{version, baselineID, s.Key, s.N, s.Detections, e.LogIndex},
				[6]any{stored.MethodVersion, stored.BaselineId, stored.Scenario, stored.N, stored.Detections, stored.LogIndex})
			values, err := common.Marshal(s.PValues)
			require.NoError(t, err)
			assert.JSONEq(t, `{"p_audit":`+string(values)+`}`, string(stored.FprValues))
			refJSON, err := common.Marshal(ref)
			require.NoError(t, err)
			assert.JSONEq(t, fmt.Sprintf(`{"source":"e2e_evaluation","environment":"lab","model":"model-a","criterion":%q,"data_sha256":%q,"aborted":0,"bundle":%s}`,
				s.Criterion, sha, refJSON), stored.Detail)
		}
		requireLogConsistent(t)
	}
	requireImported(results[0], evalVersion.Version, method.Index, baselineIndex, rt.baseline.Id)
	// A file already logged is answered from the log, even once a new
	// evaluation run would make the export refuse.
	size, _, err := LogTreeHead()
	require.NoError(t, err)
	_, err = StartEvalRuns(rt.target.Id, AuditRunOptions{Scenario: "honest"}, 1, 0)
	require.NoError(t, err)
	third, err := ImportEvalBundle(ctx, body)
	require.NoError(t, err)
	assert.Equal(t, EvalImportResult{DataSHA256: sha, Created: false, Entries: results[0].Entries}, third)
	after, _, err := LogTreeHead()
	require.NoError(t, err)
	assert.Equal(t, size, after, "a bundle is logged once")

	// Cross origin: a second database with a log of another origin.
	sourceBaseline, err := model.GetFpBaseline(rt.baseline.Id)
	require.NoError(t, err)
	altered := mutate(func(b *EvalBundle) {
		proof := b.Source.Entries[0].Proof
		require.NotEmpty(t, proof)
		hash := []byte(proof[0])
		if hash[0] == '0' {
			hash[0] = '1'
		} else {
			hash[0] = '0'
		}
		proof[0] = string(hash)
	})
	production, _ := openTestDatabase(t, "_production")
	require.NoError(t, production.AutoMigrate(append(fpTestTables(), &model.Channel{}, &model.User{}, &model.Token{})...))
	model.DB = production
	t.Setenv(EnvLogSigningKey, newLogTestKey(t, 2, "prod.example.test/fingerprint-log").skey)
	_, err = ImportEvalBundle(ctx, body)
	require.ErrorIs(t, err, ErrLogNotInitialized)
	decoy := func(criteria map[string]string) MethodDefinition {
		def := sourceDef
		audit := *def.Suite.Audit
		audit.Evaluation = criteria
		def.Suite.Audit = &audit
		return def
	}
	now := rt.log.now.Load()
	first, err := ActivateMethod(decoy(map[string]string{"honest": "result:PASS"}), now)
	require.NoError(t, err)
	second, err := ActivateMethod(decoy(nil), now)
	require.NoError(t, err)
	copied := &model.FpBaseline{ModelKey: "model-a", SourceType: sourceBaseline.SourceType, ReferenceId: sourceBaseline.ReferenceId,
		MethodVersion: first.Version, CapturedAt: sourceBaseline.CapturedAt, Status: model.FpBaselineStatusActive, Data: sourceBaseline.Data,
		Calibration: sourceBaseline.Calibration, LogIndex: model.FpLogIndexNone}
	require.NoError(t, model.CreateFpBaseline(model.DB, copied))
	_, err = InitLog(ctx)
	require.NoError(t, err)
	refusedImport(body, "The evaluated method version is not logged here")
	target, err := ActivateMethod(sourceDef, now)
	require.NoError(t, err)
	require.Equal(t, [4]string{"v1", "v2", "v2", "v3"}, [4]string{first.Version, second.Version, evalVersion.Version, target.Version},
		"the evaluated definition is v2 in the source log and v3 here")
	refusedImport(altered, "The evaluation bundle's source log proofs do not verify")
	// No rebuild compares a cross-origin bundle: one without runs, dated in
	// the future, is still refused.
	message = refusedImport(mutate(func(b *EvalBundle) {
		b.Runs, b.UnsentRunIDs = []EvalBundleRun{}, []int64{}
		b.CreatedAt = now + 10*365*86400
		resummarize(b)
	}), "No finished evaluation runs for model {{model}} under method version {{version}}")
	assert.Equal(t, map[string]any{"model": "model-a", "version": evalVersion.Version}, message.Params)
	imported, err := ImportEvalBundle(ctx, body)
	require.NoError(t, err)
	assert.True(t, imported.Created)
	targetEntry, err := model.GetLatestFpLogEntry(model.DB, model.FpLogEntryFilter{Type: string(LogEntryMethod), Subject: "method:v3"}, 0)
	require.NoError(t, err)
	require.NotNil(t, targetEntry)
	copiedBaseline, err := model.GetFpBaseline(copied.Id)
	require.NoError(t, err)
	require.GreaterOrEqual(t, copiedBaseline.LogIndex, int64(0))
	requireImported(imported, "v3", targetEntry.LogIndex, copiedBaseline.LogIndex, copied.Id)
}
