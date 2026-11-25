-- KEYS[1]  key
-- ARGV     rate, period_us, burst, cost
-- returns  {allowed, remaining, retry_after_us, reset_after_us}
local key = KEYS[1]
local rate = tonumber(ARGV[1]) / tonumber(ARGV[2])
local burst = tonumber(ARGV[3])
local cost = tonumber(ARGV[4])

local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])

local state = redis.call('HMGET', key, 'tokens', 'ts')
local tokens = tonumber(state[1])
local ts = tonumber(state[2])
if not tokens then
  tokens, ts = burst, now
end
tokens = math.min(burst, tokens + math.max(0, now - ts) * rate)

if tokens < cost then
  return {0, math.floor(tokens), math.ceil((cost - tokens) / rate), math.ceil((burst - tokens) / rate)}
end

tokens = tokens - cost
local reset = math.ceil((burst - tokens) / rate)
redis.call('HSET', key, 'tokens', tokens, 'ts', now)
redis.call('PEXPIRE', key, math.max(1, math.ceil(reset / 1000)))
return {1, math.floor(tokens), 0, reset}
