-- KEYS[1]  key
-- ARGV     interval_us, burst, cost
-- returns  {allowed, remaining, retry_after_us, reset_after_us}
local key = KEYS[1]
local interval = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])

local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])

local tat = tonumber(redis.call('GET', key))
if not tat or tat < now then
  tat = now
end

local new_tat = tat + interval * cost
local allow_at = new_tat - burst * interval

if allow_at > now then
  local remaining = math.floor((now - (tat - burst * interval)) / interval)
  return {0, math.max(remaining, 0), allow_at - now, tat - now}
end

redis.call('SET', key, new_tat, 'PX', math.ceil((new_tat - now) / 1000))
return {1, math.floor((now - allow_at) / interval), 0, new_tat - now}
