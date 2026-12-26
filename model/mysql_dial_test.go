package model

import (
	"context"
	"database/sql/driver"
	"errors"
	"net"
	"sync"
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
	network        sync.Mutex // of the fields up to refuse, for attempts side by side
	lookups, dials []string   // what was asked, in order
	hangLookups    int        // the next lookups that never answer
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
		f.network.Lock()
		f.lookups = append(f.lookups, host)
		address, hang := f.address, f.hangLookups > 0
		if hang {
			f.hangLookups--
		}
		f.network.Unlock()
		if hang {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []string{address}, nil
	}
	f.dial = func(ctx context.Context, _, address string) (net.Conn, error) {
		f.network.Lock()
		f.dials = append(f.dials, address)
		refuse, hang := f.refuse, !f.refuse && f.hangDials > 0
		if hang {
			f.hangDials--
		}
		f.network.Unlock()
		if refuse {
			return nil, errors.New("connection refused")
		}
		if hang {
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

// change changes the network while attempts may be running.
func (f *dialFixture) change(change func()) {
	f.network.Lock()
	defer f.network.Unlock()
	change()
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
		f.change(func() { f.address, f.hangLookups = "192.0.2.2", 1 })
		time.Sleep(2 * time.Minute)
		started := time.Now()
		assert.Equal(t, "192.0.2.1:3306", dial())
		assert.Zero(t, time.Since(started))
		time.Sleep(5 * time.Second)
		assert.Equal(t, "192.0.2.2:3306", dial())

		// The server moved and the old address does not answer.
		f.change(func() { f.address, f.hangDials = "192.0.2.3", 1 })
		assert.Equal(t, "192.0.2.3:3306", dial())

		f.change(func() { f.refuse, f.dials = true, nil })
		started = time.Now()
		_, err := f.DialContext(t.Context(), "db.example.com:3306")
		assert.ErrorContains(t, err, "connection refused")
		assert.Zero(t, time.Since(started), "a refused connection fails at once")
		assert.Len(t, f.dials, 2)

		lookups := len(f.lookups)
		f.change(func() { f.refuse = false })
		_, err = f.DialContext(t.Context(), "192.0.2.9:3306")
		require.NoError(t, err)
		assert.Len(t, f.lookups, lookups, "an IP address needs no query")
	})
}

func TestCompleteMySQLDSN(t *testing.T) {
	const server = "user:p@ss?w@tcp(db.example.com:3306)/app"
	for _, test := range []struct {
		dsn, want string
		prepare   bool
	}{
		{server, server + "?parseTime=true&interpolateParams=true", false},
		{server + "?charset=utf8mb4&parseTime=True&loc=Local", server + "?charset=utf8mb4&parseTime=True&loc=Local&interpolateParams=true", false},
		{server + "?charset=utf8mb4,utf8", server + "?charset=utf8mb4,utf8&parseTime=true&interpolateParams=true", false},
		{server + "?parseTime=true&interpolateParams=true", server + "?parseTime=true&interpolateParams=true", false},
		{server + "?parseTime=true&interpolateParams=false", server + "?parseTime=true&interpolateParams=false", true},
		{server + "?parseTime=true&charset=gbk", server + "?parseTime=true&charset=gbk", true},
		{server + "?parseTime=true&collation=gbk_chinese_ci", server + "?parseTime=true&collation=gbk_chinese_ci", true},
		{"no DSN", "no DSN?parseTime=true", true},
	} {
		dsn, prepare := completeMySQLDSN(test.dsn)
		assert.Equal(t, test.want, dsn)
		assert.Equal(t, test.prepare, prepare, test.dsn)
	}
}

type silentConnector struct{ driver.Connector }

func (silentConnector) Connect(ctx context.Context) (driver.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestMySQLLoginDoesNotWaitForASilentServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		connector := mysqlConnector{silentConnector{}}
		begin := time.Now()
		_, err := connector.Connect(t.Context())
		assert.Equal(t, mysqlConnectTimeout, time.Since(begin))
		assert.ErrorContains(t, err, "no connection to MySQL after 15s")
		assert.NotErrorIs(t, err, context.DeadlineExceeded, "the request had no deadline")
		assert.True(t, writeMayBeRepeated(err), "no statement was sent")

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err = connector.Connect(ctx)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.False(t, IsWriteResultUnknown(err), "no statement was sent")
	})
}
