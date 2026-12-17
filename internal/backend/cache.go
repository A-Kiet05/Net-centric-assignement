package backend

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"mangahub/internal/catalog"

	"github.com/redis/go-redis/v9"
)

type MangaCache struct {
	client  *redis.Client
	ttl     time.Duration
	enabled bool
}

func NewMangaCache(enabled bool, addr, password string, ttlSeconds int) *MangaCache {
	if !enabled || addr == "" {
		return &MangaCache{enabled: false}
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:         addr,
		Password:     password,
		DialTimeout:  500 * time.Millisecond,
		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
	})
	return &MangaCache{
		client:  rdb,
		ttl:     time.Duration(ttlSeconds) * time.Second,
		enabled: true,
	}
}

func (c *MangaCache) Close() error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Close()
}

func (c *MangaCache) key(id string) string {
	return "manga:" + id
}

func (c *MangaCache) GetManga(ctx context.Context, id string) (catalog.Manga, bool) {
	if c == nil || !c.enabled || c.client == nil {
		return catalog.Manga{}, false
	}
	val, err := c.client.Get(ctx, c.key(id)).Result()
	if err == redis.Nil {
		return catalog.Manga{}, false
	}
	if err != nil {
		log.Printf("[Redis] get %s fallback (unavailable): %v", c.key(id), err)
		return catalog.Manga{}, false
	}
	var m catalog.Manga
	if err := json.Unmarshal([]byte(val), &m); err != nil {
		return catalog.Manga{}, false
	}
	return m, true
}

func (c *MangaCache) SetManga(ctx context.Context, m catalog.Manga) {
	if c == nil || !c.enabled || c.client == nil {
		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	if err := c.client.Set(ctx, c.key(m.ID), b, c.ttl).Err(); err != nil {
		log.Printf("[Redis] set %s skipped (unavailable): %v", c.key(m.ID), err)
	}
}

func (c *MangaCache) InvalidateManga(ctx context.Context, id string) {
	if c == nil || !c.enabled || c.client == nil {
		return
	}
	if err := c.client.Del(ctx, c.key(id)).Err(); err != nil {
		log.Printf("[Redis] del %s skipped (unavailable): %v", c.key(id), err)
	}
}

func (c *MangaCache) Ping(ctx context.Context) bool {
	if c == nil || !c.enabled || c.client == nil {
		return false
	}
	return c.client.Ping(ctx).Err() == nil
}
