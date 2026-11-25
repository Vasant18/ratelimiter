-- KEYS[1]  key
-- ARGV     limit, window_us, cost, member_prefix
-- returns  {allowed, remaining, retry_after_us, reset_after_us}
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])
local member = ARGV[4]

local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])

redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window)
local count = redis.call('ZCARD', key)

if count + cost > limit then
  -- The k-th oldest entry has to expire before cost more fit.
  local k = count + cost - limit
  local oldest = redis.call('ZRANGE', key, k - 1, k - 1, 'WITHSCORES')
  local newest = redis.call('ZRANGE', key, -1, -1, 'WITHSCORES')
  return {0, limit - count, tonumber(oldest[2]) + window - now, tonumber(newest[2]) + window - now}
end

for i = 1, cost do
  redis.call('ZADD', key, now, member .. ':' .. i)
end
redis.call('PEXPIRE', key, math.ceil(window / 1000))
return {1, limit - count - cost, 0, window}
