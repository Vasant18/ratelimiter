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
local elapsed = now - idx * window

local state = redis.call('HMGET', key, 'w', 'prev', 'curr')
local w = tonumber(state[1]) or idx
local prev = tonumber(state[2]) or 0
local curr = tonumber(state[3]) or 0
if w == idx - 1 then
  prev, curr = curr, 0
elseif w ~= idx then
  prev, curr = 0, 0
end

local estimate = prev * (window - elapsed) / window + curr

local function reset_after(c, p)
  if c > 0 then return 2 * window - elapsed end
  if p > 0 then return window - elapsed end
  return 0
end

if estimate + cost > limit then
  local retry
  if curr + cost <= limit then
    -- Fits once enough of the previous window has slid out.
    retry = window * (1 - (limit - curr - cost) / prev) - elapsed
  else
    -- Fits only in the next window, where today's count becomes the previous one.
    retry = (window - elapsed) + window * (1 - (limit - cost) / curr)
  end
  return {0, math.max(0, math.floor(limit - estimate)), math.ceil(retry), reset_after(curr, prev)}
end

curr = curr + cost
redis.call('HSET', key, 'w', idx, 'prev', prev, 'curr', curr)
redis.call('PEXPIRE', key, math.ceil((2 * window - elapsed) / 1000))
return {1, math.max(0, math.floor(limit - estimate - cost)), 0, reset_after(curr, prev)}
