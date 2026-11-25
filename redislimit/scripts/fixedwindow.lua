-- KEYS[1]  key
-- ARGV     limit, window_us, cost
-- returns  {allowed, remaining, retry_after_us, reset_after_us}
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])

local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local idx = math.floor(now / window)
local reset = (idx + 1) * window - now

local state = redis.call('HMGET', key, 'w', 'c')
local count = 0
if tonumber(state[1]) == idx then
  count = tonumber(state[2])
end

if count + cost > limit then
  return {0, limit - count, reset, reset}
end

count = count + cost
redis.call('HSET', key, 'w', idx, 'c', count)
redis.call('PEXPIRE', key, math.ceil(reset / 1000))
return {1, limit - count, 0, reset}
