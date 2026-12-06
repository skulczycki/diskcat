package main

import (
	"os/user"
	"strconv"
	"sync"
)

// nameCache memoizes uid/gid lookups so repeated owners cost one lookup.
type nameCache struct {
	mu     sync.Mutex
	users  map[uint32]string
	groups map[uint32]string
}

var names = &nameCache{
	users:  make(map[uint32]string),
	groups: make(map[uint32]string),
}

func (c *nameCache) lookup(cache map[uint32]string, id uint32, fn func(string) string) string {
	key := strconv.FormatUint(uint64(id), 10)
	c.mu.Lock()
	defer c.mu.Unlock()
	if n, ok := cache[id]; ok {
		return n
	}
	n := fn(key)
	cache[id] = n
	return n
}

func userName(uid uint32) string {
	return names.lookup(names.users, uid, func(id string) string {
		u, err := user.LookupId(id)
		if err != nil {
			return ""
		}
		return u.Username
	})
}

func groupName(gid uint32) string {
	return names.lookup(names.groups, gid, func(id string) string {
		g, err := user.LookupGroupId(id)
		if err != nil {
			return ""
		}
		return g.Name
	})
}
