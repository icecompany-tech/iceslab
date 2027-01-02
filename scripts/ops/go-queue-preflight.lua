-- BullMQ 5.81.5 on Redis 7. Execute with EVAL_RO on the inspected legacy DB.
local schedules = {
    ['reset-traffic-daily'] = '5 0 * * *',
    ['reset-traffic-monthly-rolling'] = '10 0 * * *',
    ['reset-traffic-weekly'] = '15 0 * * 1',
    ['reset-traffic-monthly'] = '20 0 1 * *',
    ['review-find-expired'] = '*/30 * * * * *',
    ['review-find-exceeded-traffic'] = '*/45 * * * * *',
    ['node-healthcheck-poll'] = '*/30 * * * * *',
    ['node-metrics-poll'] = '*/15 * * * * *',
    ['torrent-observations'] = '15,45 * * * * *',
    ['node-stats-poll'] = '*/30 * * * * *',
    ['reconcile-orphan-users'] = '*/10 * * * *',
    ['prune-node-minute-traffic'] = '5 * * * *',
    ['prune-history'] = '30 3 * * *',
    ['alert-near-expiry'] = '0 9 * * *',
    ['xray-release-import'] = '*/10 * * * *',
    ['reconcile-core-installations'] = '* * * * *',
    ['core-release-import'] = '*/10 * * * *',
    ['geo-url-refresh'] = '*/10 * * * *',
    ['node-cert-renew'] = '20 * * * *',
    ['node-drawing-check'] = '40 * * * *'
}
-- These four schedules are absent in the supported v0.3.1 inventory.
local later = {
    ['torrent-observations'] = true,
    ['xray-release-import'] = true,
    ['reconcile-core-installations'] = true,
    ['core-release-import'] = true
}

local fixed = {
    wait = true, active = true, paused = true, delayed = true, prioritized = true,
    ['waiting-children'] = true, failed = true, completed = true, stalled = true,
    meta = true, id = true, events = true, pc = true, marker = true,
    limiter = true, ['stalled-check'] = true, ['repeat'] = true,
    ['metrics:completed'] = true, ['metrics:failed'] = true,
    ['metrics:completed:data'] = true, ['metrics:failed:data'] = true
}
local queues = {'inbound-sync', 'node-users', 'geo-sets', 'cron-tasks'}
local known = {}
local current = {}
local schedule_keys = {}
-- Never return a job ID, payload, or failure reason.
local counts = {
    waiting = 0, active = 0, paused = 0, prioritized = 0, waiting_children = 0,
    failed = 0, stalled = 0, delayed = 0, future_cron = 0, unclassified_keys = 0
}
local function indexed_work()
    return counts.waiting + counts.active + counts.paused + counts.prioritized +
        counts.waiting_children + counts.failed + counts.stalled
end
local cutoff = tonumber(ARGV[1])
local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)
if not cutoff or cutoff <= 0 or cutoff > now then
    return redis.error_reply('invalid legacy stop time')
end

for _, queue in ipairs(queues) do
    known[queue] = true
    local key = 'bull:' .. queue .. ':'
    if redis.call('HGET', key .. 'meta', 'version') ~= 'bullmq:5.81.5' then
        return redis.error_reply('missing or unsupported legacy queue version')
    end
    counts.waiting = counts.waiting + redis.call('LLEN', key .. 'wait')
    counts.active = counts.active + redis.call('LLEN', key .. 'active')
    counts.paused = counts.paused + redis.call('LLEN', key .. 'paused')
    counts.prioritized = counts.prioritized + redis.call('ZCARD', key .. 'prioritized')
    counts.waiting_children = counts.waiting_children + redis.call('ZCARD', key .. 'waiting-children')
    counts.failed = counts.failed + redis.call('ZCARD', key .. 'failed')
    counts.stalled = counts.stalled + redis.call('SCARD', key .. 'stalled')
    local delayed = redis.call('ZCARD', key .. 'delayed')
    local repeat_count = redis.call('ZCARD', key .. 'repeat')
    if queue ~= 'cron-tasks' then
        counts.delayed = counts.delayed + delayed
        if repeat_count ~= 0 then
            return redis.error_reply('unexpected repeat queue')
        end
    else
        if repeat_count ~= 16 and repeat_count ~= 20 then
            return redis.error_reply('incomplete legacy schedule inventory')
        end
        local entries = redis.call('ZRANGE', key .. 'repeat', 0, -1, 'WITHSCORES')
        for i = 1, #entries, 2 do
            local name, ms = entries[i], tonumber(entries[i + 1])
            local pattern = schedules[name]
            local scheduler = 'repeat:' .. name
            if not pattern or (repeat_count == 16 and later[name]) or
                not ms or ms <= 0 or ms % 1 ~= 0 or
                redis.call('HGET', key .. scheduler, 'name') ~= name or
                redis.call('HGET', key .. scheduler, 'pattern') ~= pattern then
                return redis.error_reply('unsupported legacy schedule')
            end
            for _, field in ipairs({'tz', 'limit', 'startDate', 'endDate', 'every', 'offset', 'data'}) do
                if redis.call('HEXISTS', key .. scheduler, field) ~= 0 then
                    return redis.error_reply('unsupported legacy schedule option')
                end
            end
            schedule_keys[scheduler] = true
            local id = scheduler .. ':' .. string.format('%.0f', ms)
            local score = tonumber(redis.call('ZSCORE', key .. 'delayed', id))
            if score then
                local job = redis.call('HMGET', key .. id, 'rjk', 'name', 'timestamp', 'delay',
                    'ats', 'atm', 'processedOn', 'finishedOn', 'failedReason')
                local timestamp, delay = tonumber(job[3]), tonumber(job[4])
                if ms > cutoff and math.floor(score / 4096) == ms and job[1] == name and job[2] == name and
                    timestamp and delay and delay > 0 and timestamp + delay == ms and
                    (not job[5] or job[5] == '0') and (not job[6] or job[6] == '0') and
                    not job[7] and not job[8] and not job[9] then
                    current[id] = true
                    counts.future_cron = counts.future_cron + 1
                end
            elseif indexed_work() == 0 then
                return redis.error_reply('missing scheduled occurrence')
            end
        end
        counts.delayed = counts.delayed + delayed - counts.future_cron
    end
end

if indexed_work() + counts.delayed ~= 0 then
    return cjson.encode(counts)
end

-- Detect historical queues, orphaned jobs and locks left outside the state indexes.
-- A large/unreadable keyspace is inconclusive; bound the work in Redis's main thread.
local cursor = '0'
local unclassified = {}
for _ = 1, 256 do
    local page = redis.call('SCAN', cursor, 'MATCH', 'bull:*', 'COUNT', 128)
    cursor = page[1]
    for _, full_key in ipairs(page[2]) do
        local queue, suffix = string.match(full_key, '^bull:([^:]+):(.+)$')
        if not queue or not known[queue] then
            return redis.error_reply('unrecognized BullMQ namespace')
        end
        if not fixed[suffix] and
            not (queue == 'cron-tasks' and (current[suffix] or schedule_keys[suffix])) and
            not redis.call('ZSCORE', 'bull:' .. queue .. ':completed', suffix) then
            if not unclassified[full_key] then
                unclassified[full_key] = true
                counts.unclassified_keys = counts.unclassified_keys + 1
            end
        end
    end
    if cursor == '0' then
        return cjson.encode(counts)
    end
end
return redis.error_reply('BullMQ inventory scan budget exceeded')
