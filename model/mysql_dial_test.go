package model

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dialFixture is a network in which an attempt can hang, as after a lost packet.
type dialFixture struct {
	mysqlDialer
	lookups, dials []string // what was asked, in order
	hangLookups    int      // the next lookups that never answer
	hangDials      int
	lateDials      time.Duration // hanging connections open after this long, 0 = never
	address        string
	refuse         bool
	opened, closed atomic.Int32
}

type fixtureConn struct {
	net.Conn
	fixture *dialFixture
	address string
}

func (c *fixtureConn) Close() error {
	c.fixture.closed.Add(1)
	return nil
}

func newDialFixture() *dialFixture {
	f := &dialFixture{address: "192.0.2.1"}
	f.hosts = map[string]*mysqlHost{}
	f.lookup = func(ctx context.Context, host string) ([]string, error) {
		f.lookups = append(f.lookups, host)
		if f.hangLookups > 0 {
			f.hangLookups--
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []string{f.address}, nil
	}
	f.dial = func(ctx context.Context, _, address string) (net.Conn, error) {
		f.dials = append(f.dials, address)
		if f.refuse {
			return nil, errors.New("connection refused")
		}
		if f.hangDials > 0 {
			f.hangDials--
			if f.lateDials == 0 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			time.Sleep(f.lateDials)
		}
		f.opened.Add(1)
		return &fixtureConn{fixture: f, address: address}, nil
	}
	return f
}

func TestMySQLDialerOutlastsLostPackets(t *testing.T) {
	const address = "db.example.com:3306"
	for _, tc := range []struct {
		name    string
		prepare func(f *dialFixture)
		waits   time.Duration
	}{
		{"nothing lost", func(*dialFixture) {}, 0},
		{"DNS query lost", func(f *dialFixture) { f.hangLookups = 1 }, time.Second},
		{"first packet lost", func(f *dialFixture) { f.hangDials = 1 }, time.Second},
		{"two packets lost", func(f *dialFixture) { f.hangDials = 2 }, 2 * time.Second},
		{"connection opens after another one", func(f *dialFixture) { f.hangDials, f.lateDials = 1, 5*time.Second }, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newDialFixture()
				tc.prepare(f)
				started := time.Now()
				conn, err := f.DialContext(t.Context(), address)
				require.NoError(t, err)
				assert.Equal(t, tc.waits, time.Since(started))
				assert.Equal(t, "192.0.2.1:3306", conn.(*fixtureConn).address)
				time.Sleep(10 * time.Second)
				assert.Equal(t, f.opened.Load()-1, f.closed.Load(), "every connection but the one in use is closed")
			})
		})
	}
}

func TestMySQLDialerRemembersAddresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newDialFixture()
		dial := func() string {
			conn, err := f.DialContext(t.Context(), "db.example.com:3306")
			require.NoError(t, err)
			return conn.(*fixtureConn).address
		}
		dial()
		dial()
		assert.Len(t, f.lookups, 1)

		// Old addresses are used while the query for new ones runs.
		f.address, f.hangLookups = "192.0.2.2", 1
		time.Sleep(2 * time.Minute)
		started := time.Now()
		assert.Equal(t, "192.0.2.1:3306", dial())
		assert.Zero(t, time.Since(started))
		time.Sleep(5 * time.Second)
		assert.Equal(t, "192.0.2.2:3306", dial())

		// The server moved and the old address does not answer.
		f.address, f.hangDials = "192.0.2.3", 1
		assert.Equal(t, "192.0.2.3:3306", dial())

		f.refuse, f.dials = true, nil
		started = time.Now()
		_, err := f.DialContext(t.Context(), "db.example.com:3306")
		assert.ErrorContains(t, err, "connection refused")
		assert.Zero(t, time.Since(started), "a refused connection fails at once")
		assert.Len(t, f.dials, 2)

		lookups := len(f.lookups)
		f.refuse = false
		_, err = f.DialContext(t.Context(), "192.0.2.9:3306")
		require.NoError(t, err)
		assert.Len(t, f.lookups, lookups, "an IP address needs no query")
	})
}

// The driver escapes parameters for UTF-8, so only a DSN that keeps the
// default character set, or names a UTF-8 one, gets them put into the text.
func TestInterpolateMySQLParamsOnlyWithUTF8(t *testing.T) {
	for dsn, want := range map[string]string{
		"u:p@tcp(h:3306)/db": "u:p@tcp(h:3306)/db?interpolateParams=true",
		"u:p@tcp(h:3306)/db?parseTime=true&charset=utf8mb4":         "u:p@tcp(h:3306)/db?parseTime=true&charset=utf8mb4&interpolateParams=true",
		"u:a?b/c=1@tcp(h)/db?collation=utf8mb4_bin":                 "u:a?b/c=1@tcp(h)/db?collation=utf8mb4_bin&interpolateParams=true",
		"u:p@tcp(h:3306)/db?charset=gbk&parseTime=true":             "u:p@tcp(h:3306)/db?charset=gbk&parseTime=true",
		"u:p@tcp(h:3306)/db?parseTime=true&collation=sjis_bin":      "u:p@tcp(h:3306)/db?parseTime=true&collation=sjis_bin",
		"u:p@tcp(h:3306)/db?interpolateParams=false&parseTime=true": "u:p@tcp(h:3306)/db?interpolateParams=false&parseTime=true",
	} {
		assert.Equal(t, want, interpolateMySQLParams(dsn))
	}
}
