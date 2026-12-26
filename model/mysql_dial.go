package model

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	// mysqlDialRetryAfter is when a connection that is not open yet gets
	// company. A lost packet costs seconds: 5 for a DNS query, 1, 3, 7 … for
	// the first packet of a connection. A second try takes milliseconds.
	mysqlDialRetryAfter = time.Second
	mysqlDialAttempts   = 4
	mysqlDialTimeout    = 30 * time.Second
	// mysqlHostFreshFor is how long the addresses of a host are used without
	// asking again. Older ones are used too, while a query for new ones runs.
	mysqlHostFreshFor = time.Minute
)

func init() {
	mysql.RegisterDialContext("tcp", (&mysqlDialer{
		lookup: net.DefaultResolver.LookupHost,
		dial:   (&net.Dialer{}).DialContext,
		hosts:  map[string]*mysqlHost{},
	}).DialContext)
}

// interpolateMySQLParams makes the driver put the parameters of a statement
// that was not prepared into its text: one round trip instead of preparing it,
// running it and closing it. GORM prepares its statements itself and is not
// affected; the transactions of runSave do without. The driver escapes for UTF-8,
// so a DSN that asks for another character set stays as it is, like one that
// decides on the parameter itself.
func interpolateMySQLParams(dsn string) string {
	// The parameters follow the last slash; a password can hold a "?".
	_, query, hasQuery := strings.Cut(dsn[strings.LastIndex(dsn, "/")+1:], "?")
	for param := range strings.SplitSeq(query, "&") {
		name, value, _ := strings.Cut(param, "=")
		if name == "interpolateParams" || (name == "charset" || name == "collation") && !strings.HasPrefix(strings.ToLower(value), "utf8") {
			return dsn
		}
	}
	separator := "?"
	if hasQuery {
		separator = "&"
	}
	return dsn + separator + "interpolateParams=true"
}

// mysqlDialer opens the connections to MySQL servers. Requests keep waiting for
// new ones, because the pool drops idle and old ones: it remembers the addresses
// of the host, and an attempt that hangs does not hold up the request.
type mysqlDialer struct {
	lookup func(ctx context.Context, host string) ([]string, error)
	dial   func(ctx context.Context, network, address string) (net.Conn, error)

	mu    sync.Mutex
	hosts map[string]*mysqlHost
}

type mysqlHost struct {
	addresses  []string
	resolvedAt time.Time
	refreshing bool
}

func (d *mysqlDialer) DialContext(ctx context.Context, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, mysqlDialTimeout)
	defer cancel()
	return firstSuccess(ctx, func(ctx context.Context, attempt int) (net.Conn, error) {
		// The first attempt may use old addresses; the others ask again, in
		// case the server has moved.
		addresses, err := d.resolve(ctx, host, attempt == 0)
		if err != nil {
			return nil, err
		}
		var errs []error
		for i := range addresses {
			// Each attempt begins with another address.
			conn, err := d.dial(ctx, "tcp", net.JoinHostPort(addresses[(attempt+i)%len(addresses)], port))
			if err == nil {
				return conn, nil
			}
			errs = append(errs, err)
		}
		return nil, errors.Join(errs...)
	}, func(conn net.Conn) { _ = conn.Close() })
}

// resolve returns the addresses of host, with useOld those of an earlier query
// when there are any.
func (d *mysqlDialer) resolve(ctx context.Context, host string, useOld bool) ([]string, error) {
	if host == "" || net.ParseIP(host) != nil {
		return []string{host}, nil
	}
	d.mu.Lock()
	known := d.hosts[host]
	if known != nil && useOld {
		addresses := known.addresses
		if time.Since(known.resolvedAt) > mysqlHostFreshFor && !known.refreshing {
			known.refreshing = true
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), mysqlDialTimeout)
				defer cancel()
				_, _ = d.resolve(ctx, host, false)
				d.mu.Lock()
				known.refreshing = false
				d.mu.Unlock()
			}()
		}
		d.mu.Unlock()
		return addresses, nil
	}
	d.mu.Unlock()

	addresses, err := firstSuccess(ctx, func(ctx context.Context, _ int) ([]string, error) {
		return d.lookup(ctx, host)
	}, nil)
	if err != nil {
		return nil, err
	}
	slices.Sort(addresses) // DNS servers rotate them
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hosts[host] = &mysqlHost{addresses: addresses, resolvedAt: time.Now()}
	return addresses, nil
}

// firstSuccess runs attempt, and again beside it each time none has answered for
// another mysqlDialRetryAfter, up to mysqlDialAttempts times. An attempt that
// fails is repeated once at most. It returns the first result and passes later
// ones to discard.
func firstSuccess[T any](ctx context.Context, attempt func(ctx context.Context, attempt int) (T, error), discard func(T)) (T, error) {
	type outcome struct {
		value T
		err   error
	}
	var none T
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	outcomes := make(chan outcome, mysqlDialAttempts)
	var errs []error
	started, finished := 0, 0
	start := func() {
		number := started
		started++
		go func() {
			value, err := attempt(ctx, number)
			outcomes <- outcome{value, err}
		}()
	}
	leave := func() {
		if discard == nil || started == finished {
			return
		}
		go func(pending int) {
			for range pending {
				if late := <-outcomes; late.err == nil {
					discard(late.value)
				}
			}
		}(started - finished)
	}
	start()
	retry := time.NewTicker(mysqlDialRetryAfter)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			leave()
			return none, errors.Join(append(errs, ctx.Err())...)
		case <-retry.C:
			if started < mysqlDialAttempts {
				start()
			}
		case done := <-outcomes:
			finished++
			if done.err == nil {
				leave()
				return done.value, nil
			}
			if errs = append(errs, done.err); finished < started {
				continue
			}
			if started > 1 {
				return none, errors.Join(errs...)
			}
			start()
		}
	}
}
