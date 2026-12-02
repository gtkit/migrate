package migration

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"hash/fnv"
	"time"
)

// defaultLockTimeout 是获取迁移锁的默认最长等待时间.
const defaultLockTimeout = 10 * time.Second

// lockReleaseTimeout 是释放锁时独立上下文的超时（与业务上下文无关，保证取消后仍能释放）.
const lockReleaseTimeout = 10 * time.Second

// mysqlLockNameMax 是 MySQL GET_LOCK 锁名的长度上限（MySQL 5.7+ 强制，超长直接报错）.
const mysqlLockNameMax = 64

// deriveMySQLLockName 由数据库名与账本表名稳定派生 MySQL 锁名.
// 超过 64 字符时截断并追加 FNV-64a 哈希后缀，保证稳定且不同输入不碰撞.
func deriveMySQLLockName(dbName, tableName string) string {
	name := "migrate:" + dbName + ":" + tableName
	if len(name) <= mysqlLockNameMax {
		return name
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	suffix := fmt.Sprintf(":%x", h.Sum64())
	return name[:mysqlLockNameMax-len(suffix)] + suffix
}

// acquireMySQLLock 在专属连接上获取和释放会话锁。锁名为空时按库名和账本表名派生。
func acquireMySQLLock(ctx context.Context, pool *sql.DB, lockName, tableName string, timeout time.Duration) (*sql.Conn, func(), error) {
	// GET_LOCK 的超时参数以秒为单位，至少为 1 秒.
	timeoutSec := max(1, int(timeout.Seconds()))

	// 用专属 *sql.Conn 获取锁：GET_LOCK 是会话锁，获取与释放必须在同一连接上，
	// 且不能用绑业务 ctx 的事务（取消后无法可靠释放）.
	conn, err := pool.Conn(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("reserve lock connection: %w", err)
	}

	if lockName == "" {
		var dbName sql.NullString
		if err := conn.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&dbName); err != nil {
			markBadConn(conn)
			_ = conn.Close()
			return nil, nil, fmt.Errorf("resolve database name for lock: %w", err)
		}
		lockName = deriveMySQLLockName(dbName.String, tableName)
	}

	var result sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", lockName, timeoutSec).Scan(&result); err != nil {
		// 查询出错（网络/取消）时服务端可能已授锁而客户端不知道：
		// 标坏连接物理关闭、结束会话，未确认的锁随会话释放，绝不带锁归还连接池.
		markBadConn(conn)
		_ = conn.Close()
		return nil, nil, fmt.Errorf("acquire mysql lock %q: %w", lockName, err)
	}
	if !result.Valid || result.Int64 != 1 {
		// 服务端明确拒绝（等待超时），连接状态确定，可正常归还.
		_ = conn.Close()
		return nil, nil, fmt.Errorf("%w: mysql advisory lock %q not acquired within %ds", ErrLockNotAcquired, lockName, timeoutSec)
	}

	release := func() {
		// 用独立上下文释放：即使业务 ctx 已取消/超时，RELEASE_LOCK 仍能执行.
		relCtx, cancel := context.WithTimeout(context.Background(), lockReleaseTimeout)
		defer cancel()

		var released sql.NullInt64
		err := conn.QueryRowContext(relCtx, "SELECT RELEASE_LOCK(?)", lockName).Scan(&released)
		if err != nil || !released.Valid || released.Int64 != 1 {
			// 释放不确定：标记为坏连接，Close 时物理关闭、结束会话，确保命名锁被释放.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}
	return conn, release, nil
}

// markBadConn 将专属连接标记为坏连接：随后的 Close 会物理关闭并结束数据库会话，
// 而非归还连接池.用于锁状态或会话状态不确定的场景（未确认的锁随会话结束而释放）.
func markBadConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
