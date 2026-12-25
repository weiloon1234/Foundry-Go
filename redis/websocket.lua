-- One explicitly namespaced standalone Redis authority. Application JSON stays
-- opaque text; cjson never rounds payload integers, IDs or decimal values.
local base, policy = ARGV[1], ARGV[2]
local limits, request = cjson.decode(ARGV[3]), cjson.decode(ARGV[4])
local metadata, connections = KEYS[1], KEYS[2]
local bad = false
local max_time, max_revision = 253402300799999, 9007199254740991
local function integer(n, lo, hi)
    return type(n) == 'number' and n >= lo and n <= hi and n == math.floor(n)
end
local function digest(text)
    return type(text) == 'string' and #text == 64 and not text:find('[^0-9a-f]')
end
local function identity(text)
    return type(text) == 'string' and #text == 36 and text:sub(9,9) == '-' and text:sub(14,14) == '-' and text:sub(19,19) == '-' and text:sub(24,24) == '-' and #text:gsub('%-', '') == 32 and not text:gsub('%-', ''):find('[^0-9a-f]')
end
local function kind(key, expected)
    local actual = redis.call('TYPE', key).ok
    if actual ~= 'none' and actual ~= expected then bad = true; return false end
    return true
end
local function unsigned(text, maximum)
    if type(text) ~= 'string' or #text > 16 or not text:match('^%d+$') then bad = true; return 0 end
    local number = tonumber(text)
    if not integer(number, 0, maximum) then bad = true; return 0 end
    return number
end
-- ARGV[5] is the history gate: '0' selects the layout without history (four
-- metadata fields, no epoch, no scope keys); '1' selects layout 2 with per-scope
-- history, the epoch hash and publication. ARGV[6] is the topic, for the check and
-- the history operations. ARGV[7..10] are used by an append only: candidate epoch,
-- envelope head, envelope tail and the per-channel scope cap.
local history = ARGV[5] == '1'
if not history and ARGV[5] ~= '0' then return {-1} end
local epoch_key = base .. ':epoch'
local fields = history and 5 or 4
if not kind(metadata, 'hash') or not kind(connections, 'zset') then return {-1} end
-- Metadata of another layout is named before any policy comparison and is
-- never written: the fleet that wrote it must be replaced, not mixed. Only
-- layout 2 has the layout field.
if not history and redis.call('HSTRLEN', metadata, 'layout') > 0 then return {-9} end
if redis.call('HLEN', metadata) > fields then return {-1} end
if redis.call('HSTRLEN',metadata,'policy')>64 or redis.call('HSTRLEN',metadata,'limits')>2048 or redis.call('HSTRLEN',metadata,'time')>16 or redis.call('HSTRLEN',metadata,'revision')>16 or (history and redis.call('HSTRLEN',metadata,'layout')>1) then return {-1} end
local previous = redis.call('HGET', metadata, 'policy')
if previous and history and redis.call('HGET', metadata, 'layout') ~= '2' then return {-9} end
if previous and (redis.call('HLEN',metadata)~=fields or not redis.call('HGET',metadata,'time') or not redis.call('HGET',metadata,'revision')) then return {-1} end
local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
if previous and (previous ~= policy or redis.call('HGET', metadata, 'limits') ~= ARGV[3]) then
    -- Without history, the state of another policy is unused when no connection holds a lease and no hub listens
    -- to the topic: a check, by a starting hub or by a disconnect call of a publisher, then replaces it instead of
    -- waiting for its expiry. PUBLISH answers the number of listeners, and a hub of another policy drops this
    -- envelope. A missing permission keeps the wait.
    local function may(...) return type(redis.acl_check_cmd) == 'function' and redis.acl_check_cmd(...) end
    if history or request.op ~= 'check'
        or not (may('ZCOUNT', connections, '0', '0') and may('PUBLISH', ARGV[6], 'x') and may('DEL', metadata, connections))
        or redis.call('ZCOUNT', connections, '(' .. string.format('%.0f', now), '+inf') ~= 0
        or redis.call('PUBLISH', ARGV[6], cjson.encode({policy = policy})) ~= 0 then return {-2} end
    redis.call('DEL', metadata, connections)
    previous = false
end
-- After the policy comparison: connections stored under a higher limit are a conflict, not corrupt state.
if redis.call('ZCARD', connections) > limits.connections then return {-1} end
if not previous and (redis.call('EXISTS', metadata) ~= 0 or redis.call('EXISTS', connections) ~= 0) then return {-1} end
local last = unsigned(redis.call('HGET', metadata, 'time') or '0', max_time)
local revision = unsigned(redis.call('HGET', metadata, 'revision') or '0', max_revision)
if bad then return {-1} end
if not integer(now, 0, max_time - limits.retention) then return {-5} end
-- Authority time never moves backwards: a server clock stepped back by at most
-- the retention window is clamped to the last committed time instead of
-- failing every operation. A larger gap is corrupt or unrecoverable state.
if now < last then
    if last - now > limits.retention then return {-5} end
    now = last
end
-- A call that creates metadata starts a new namespace: the epoch of any earlier
-- one is removed after every check that can refuse above and before the epoch is
-- read, so a restarted revision counter never shares an epoch with the old one.
-- It can only move state toward absent.
-- The permission to delete it is checked first: a user without it gets the refusal, not a script error.
if history and not previous and (type(redis.acl_check_cmd) ~= 'function' or not redis.acl_check_cmd('DEL', epoch_key)) then return {-7} end
if history and not previous then redis.call('DEL', epoch_key) end
local expiry = now + limits.ttl
local changed = not previous
-- Metadata and expiry refresh are skipped while nothing changed and the last
-- commit is recent, so frequent lease renewals avoid rewriting one shared key.
local refresh = math.min(1000, math.floor(limits.ttl / 4))
local function commit_metadata()
    if not changed and now - last < refresh then return end
    if history then redis.call('HSET', metadata, 'policy', policy, 'limits', ARGV[3], 'time', string.format('%.0f', now), 'revision', string.format('%.0f', revision), 'layout', '2')
    else redis.call('HSET', metadata, 'policy', policy, 'limits', ARGV[3], 'time', string.format('%.0f', now), 'revision', string.format('%.0f', revision)) end
    redis.call('PEXPIRE', metadata, limits.retention)
    redis.call('PEXPIRE', connections, 2 * limits.ttl)
    if history then redis.call('PEXPIRE', epoch_key, limits.retention) end
end
local function next_revision()
    if revision >= max_revision then return nil end
    revision = revision + 1
    changed = true
    return revision
end
local function connection_key(id) return base .. ':connection:' .. id end
local function subject_key(id) return base .. ':subject:' .. id end
local function presence_keys(scope) return base .. ':presence:' .. scope .. ':leases', base .. ':presence:' .. scope .. ':data' end
local function live(id)
    local score = redis.call('ZSCORE', connections, id)
    if not score then return false end
    local deadline = tonumber(score)
    if not integer(deadline, 0, max_time) then bad = true; return false end
    return deadline > now
end
local function member_record(encoded)
    if type(encoded) ~= 'string' or #encoded > 6 * limits.member_bytes + 512 then bad = true; return nil end
    local ok, record = pcall(cjson.decode, encoded)
    if not ok or type(record) ~= 'table' or type(record.subject) ~= 'string' or (record.subject ~= '' and not digest(record.subject))
        or type(record.presence) ~= 'boolean' or type(record.data) ~= 'string' or #record.data > limits.member_bytes
        or (record.presence and (record.subject == '' or record.data == '')) or (not record.presence and record.data ~= '') then bad = true; return nil end
    return record
end
local function load_connection(id)
    local key = connection_key(id)
    if not kind(key, 'hash') then return nil end
    local length = redis.call('HLEN', key)
    if length == 0 then return nil end
    if length > limits.subscriptions + 1 or redis.call('PTTL', key) < 0 then bad = true; return nil end
    if redis.call('HSTRLEN',key,'owner') ~= 36 then bad=true;return nil end
    local owner = redis.call('HGET', key, 'owner')
    if not identity(owner) then bad = true; return nil end
    local records, fields = {}, redis.call('HKEYS', key)
    for _, field in ipairs(fields) do
        if field ~= 'owner' then
            if not digest(field) or redis.call('HSTRLEN',key,field)>6*limits.member_bytes+512 then bad=true;return nil end
            local record = member_record(redis.call('HGET',key,field))
            if not record then return nil end
            records[field] = record
        end
    end
    return {key=key, owner=owner, records=records, count=length-1}
end
local function prune_subject(subject)
    local key = subject_key(subject)
    if not kind(key, 'zset') or redis.call('ZCARD', key) > limits.connections then bad = true; return nil end
    local ids = redis.call('ZRANGE', key, 0, -1, 'WITHSCORES')
    for i = 1, #ids, 2 do
        if not identity(ids[i]) or not integer(tonumber(ids[i+1]), 0, max_time) then bad = true; return nil end
        if tonumber(ids[i+1]) <= now or not live(ids[i]) then redis.call('ZREM', key, ids[i]) end
    end
    return key
end
-- Lua string comparison follows the server's collation locale; identity order
-- must be bytewise so every Redis selects the same representative record.
local function byte_less(a, b)
    for i = 1, math.min(#a, #b) do
        local x, y = a:byte(i), b:byte(i)
        if x ~= y then return x < y end
    end
    return #a < #b
end
local function load_presence(scope)
    local leases, data = presence_keys(scope)
    if not kind(leases, 'zset') or not kind(data, 'hash') then return nil end
    local count = redis.call('ZCARD', leases)
    if count > limits.connections or redis.call('HLEN', data) ~= count then bad = true; return nil end
    local rows, members = redis.call('ZRANGE', leases, 0, -1, 'WITHSCORES'), {}
    local records = {}
    local subject_count, pruned = 0, false
    for i = 1, #rows, 2 do
        local id, deadline = rows[i], tonumber(rows[i+1])
        if not identity(id) or not integer(deadline, 0, max_time) then bad = true; return nil end
        if deadline <= now or not live(id) then
            redis.call('ZREM', leases, id); redis.call('HDEL', data, id)
            pruned = true
        else
            if redis.call('HSTRLEN', data, id) > 6 * limits.member_bytes + 512 then bad = true; return nil end
            local record = member_record(redis.call('HGET', data, id))
            if not record or not record.presence then bad = true; return nil end
            records[id]=record
            local member = members[record.subject]
            if not member then
                subject_count = subject_count + 1
                if subject_count > limits.members then bad = true; return nil end
                member = {id=record.subject, data=record.data, connections=0, selected=id}
                members[record.subject] = member
            end
            member.connections = member.connections + 1
            if byte_less(member.selected, id) then member.data=record.data; member.selected=id end
        end
    end
    return {leases=leases, data=data, members=members, count=subject_count,records=records,pruned=pruned}
end
-- Every presence change (join, leave, close, restored or expired entries)
-- advances the revision; an unchanged read reuses it and rewrites no state.
local function presence_snapshot(group, changed_scope)
    -- Members are returned unordered; the adapter sorts them by bytes.
    local members = {}
    for _, member in pairs(group.members) do
        table.insert(members, {id=member.id, data=member.data, connections=member.connections})
    end
    local current = revision
    if changed_scope or group.pruned or revision == 0 then
        current = next_revision()
        if not current then return nil end
    end
    commit_metadata()
    -- Empty arrays are explicit: cjson encodes an empty Lua table as an object.
    local text = #members == 0 and '[]' or cjson.encode(members)
    return '{"revision":' .. string.format('%.0f', current) .. ',"members":' .. text .. '}'
end
local function remove_presence(scope, id)
    local leases, data = presence_keys(scope)
    redis.call('ZREM', leases, id); redis.call('HDEL', data, id)
end
-- History (layout 2). Everything below runs only when the gate ARGV[5] is '1'.
-- The history operations read and write per-scope keys:
--   <base>:scope:<hash>:order      zset  message id -> internal revision
--   <base>:scope:<hash>:deadlines  zset  message id -> deadline ms
--   <base>:scope:<hash>:data       hash  message id -> canonical event frame
--   <base>:scope:<hash>:info       hash  policy, settings, bytes, epoch
--   <base>:scopes:<channel>        zset  index of a channel's scopes (cap only)
--   <base>:epoch                   hash  id (the namespace epoch), b:<channel>
-- Revisions never reach a client; the epoch is created by exactly one command,
-- the HSET of append phase B, and removed by the metadata-creating DEL of the
-- preamble, by the repair of an invalid hash and by the adapter's load
-- transaction (which is not part of this script).
local function fmt(n) return string.format('%.0f', n) end
local function hex32(text)
    return type(text) == 'string' and #text == 32 and not text:find('[^0-9a-f]') and text ~= string.rep('0', 32)
end
local function parse_uint(text, maximum)
    if type(text) ~= 'string' or #text > 16 or not text:match('^%d+$') then return nil end
    local number = tonumber(text)
    if not integer(number, 0, maximum) then return nil end
    return number
end
-- epoch_state is read-only: the stored epoch id, or nil with damaged set when
-- the hash exists but is wrong-typed, oversized or holds no valid id.
local function epoch_state()
    local actual = redis.call('TYPE', epoch_key).ok
    if actual == 'none' then return nil, false end
    if actual ~= 'hash' or redis.call('HLEN', epoch_key) > 257 then return nil, true end
    local id = redis.call('HGET', epoch_key, 'id')
    if not hex32(id) then return nil, true end
    return id, false
end
local function scope_keys(hash)
    local prefix = base .. ':scope:' .. hash
    return prefix .. ':order', prefix .. ':deadlines', prefix .. ':data', prefix .. ':info'
end
local function channel_name(text)
    return type(text) == 'string' and #text >= 1 and #text <= 128 and text:match('^[a-z0-9][a-z0-9_.%-]*$') ~= nil
end
local function replay_request()
    return channel_name(request.channel) and integer(request.replay_messages, 1, 1024) and integer(request.replay_bytes, 1, 4194304)
        and integer(request.replay_ttl, 1, 86400000) and request.replay_ttl <= limits.retention
end
local function replay_settings()
    return fmt(request.replay_messages) .. ':' .. fmt(request.replay_bytes) .. ':' .. fmt(request.replay_ttl)
end
local function topic_valid(topic)
    local namespace = base:match('^foundry:[%w%-]+:v1:([^:]+:[^:]+):')
    if not namespace or type(topic) ~= 'string' or #topic > 1024 then return false end
    local prefix = 'foundry:pubsub:v1:' .. namespace .. ':'
    return topic:sub(1, #prefix) == prefix
end
-- A scope is absent (no key), invalid (any key wrong-typed or inconsistent, or no
-- epoch to belong to) or valid. One function decides, for appends and reads.
local function scope_state(hash, epoch, settings)
    local order, deadlines, data, info = scope_keys(hash)
    local t_order, t_deadlines = redis.call('TYPE', order).ok, redis.call('TYPE', deadlines).ok
    local t_data, t_info = redis.call('TYPE', data).ok, redis.call('TYPE', info).ok
    if t_order == 'none' and t_deadlines == 'none' and t_data == 'none' and t_info == 'none' then return {status = 'absent'} end
    local invalid = {status = 'invalid'}
    if not epoch or t_order ~= 'zset' or t_deadlines ~= 'zset' or t_data ~= 'hash' or t_info ~= 'hash' then return invalid end
    if redis.call('HLEN', info) ~= 4 then return invalid end
    local stored = redis.call('HMGET', info, 'policy', 'settings', 'bytes', 'epoch')
    local size = parse_uint(stored[3], request.replay_bytes)
    if stored[1] ~= policy or stored[2] ~= settings or stored[4] ~= epoch or not size then return invalid end
    local count = redis.call('ZCARD', order)
    if count < 1 or count > request.replay_messages or redis.call('ZCARD', deadlines) ~= count or redis.call('HLEN', data) ~= count then return invalid end
    local newest = redis.call('ZRANGE', order, -1, -1, 'WITHSCORES')
    local revision_of_newest = tonumber(newest[2])
    if not identity(newest[1]) or not integer(revision_of_newest, 1, max_revision) then return invalid end
    local expired = redis.call('ZCOUNT', deadlines, '-inf', fmt(now))
    return {status = 'valid', count = count, bytes = size, expired = expired, live = count - expired, head_id = newest[1], head_rev = revision_of_newest}
end

-- append: phase A decides everything that can refuse and writes nothing new;
-- phase B holds only commands that cannot fail once phase A passed, and its
-- last command is the PUBLISH of the envelope.
local function append_command()
    -- Phase A.
    local frame = request.frame
    if not replay_request() or not digest(request.scope) or type(request.has_room) ~= 'boolean' or not identity(request.message)
        or type(frame) ~= 'string' or #frame < 1 or #frame > math.min(request.replay_bytes, limits.frame_bytes) then return {-1} end
    local topic, candidate, head, tail = ARGV[6], ARGV[7], ARGV[8], ARGV[9]
    local max_scopes = type(ARGV[10]) == 'string' and #ARGV[10] <= 6 and ARGV[10]:match('^%d+$') and tonumber(ARGV[10]) or nil
    if not topic_valid(topic) or not hex32(candidate) or type(head) ~= 'string' or #head < 1 or head:sub(1, 1) ~= '{'
        or type(tail) ~= 'string' or select(2, tail:gsub('%%s', '')) ~= 3 or select(2, tail:gsub('%%', '')) ~= 3
        or not max_scopes or not integer(max_scopes, 1, 262144) then return {-1} end
    if revision >= max_revision then return {-5} end
    local order, deadlines, data, info = scope_keys(request.scope)
    local index = base .. ':scopes:' .. request.channel
    -- Redis 7 checks permissions without executing a command. Scripts have no
    -- rollback, so each command phase B sends is preflighted once, on the key it
    -- is most narrowly applied to: the first scope key of its kind, the index, the
    -- epoch, metadata or connections. This assumes the keys of a namespace are
    -- granted by one pattern, as the deploy tooling renders (a prefix).
    if type(redis.acl_check_cmd) ~= 'function' or not redis.acl_check_cmd('PUBLISH', topic, 'x')
        or not redis.acl_check_cmd('ZADD', order, '1', 'x') or not redis.acl_check_cmd('ZADD', index, '1', 'x')
        or not redis.acl_check_cmd('ZREM', order, 'x') or not redis.acl_check_cmd('ZREM', index, 'x')
        or not redis.acl_check_cmd('HSET', data, 'x', 'x') or not redis.acl_check_cmd('HSET', epoch_key, 'x', 'x')
        or not redis.acl_check_cmd('HSET', metadata, 'x', 'x') or not redis.acl_check_cmd('HDEL', data, 'x')
        or not redis.acl_check_cmd('PEXPIRE', order, '1') or not redis.acl_check_cmd('PEXPIRE', index, '1')
        or not redis.acl_check_cmd('PEXPIRE', epoch_key, '1') or not redis.acl_check_cmd('PEXPIRE', metadata, '1')
        or not redis.acl_check_cmd('PEXPIRE', connections, '1')
        or not redis.acl_check_cmd('DEL', order) or not redis.acl_check_cmd('DEL', index)
        or not redis.acl_check_cmd('DEL', epoch_key) then return {-7} end
    local epoch, epoch_damaged = epoch_state()
    local settings = replay_settings()
    local state = scope_state(request.scope, epoch, settings)
    if state.status == 'valid' and redis.call('HEXISTS', data, request.message) == 1 then return {-8} end
    local repair = state.status == 'invalid'
    local previous_revision = 0
    local victims, size = {}, 0
    if state.status == 'valid' then
        size = state.bytes
        if state.live > 0 then previous_revision = state.head_rev end
        -- Victims leave oldest first: the expired prefix, then the entries that
        -- the count or the byte bound pushes out. Each costs one HSTRLEN.
        local ranked = {}
        if state.expired > 0 then ranked = redis.call('ZRANGE', order, 0, state.expired - 1) end
        local function ranked_id(i)
            while #ranked <= i do
                local chunk = redis.call('ZRANGE', order, #ranked, #ranked + 15)
                if #chunk == 0 then return nil end
                for _, id in ipairs(chunk) do ranked[#ranked + 1] = id end
            end
            return ranked[i + 1]
        end
        local function victim()
            local id = ranked_id(#victims)
            local length = id and identity(id) and redis.call('HSTRLEN', data, id) or 0
            if length < 1 or length > size then repair = true; return false end
            victims[#victims + 1] = id
            size = size - length
            return true
        end
        for _ = 1, state.expired do
            if not victim() then break end
        end
        while not repair and (state.count - #victims >= request.replay_messages or size + #frame > request.replay_bytes) do
            if not victim() then break end
        end
        if repair then victims, size, previous_revision = {}, 0, 0 end
    end
    local index_damaged = false
    local pruned, cap_victim = {}, nil
    local index_kind = redis.call('TYPE', index).ok
    if index_kind ~= 'none' and index_kind ~= 'zset' then
        index_damaged = true
    elseif index_kind == 'zset' then
        pruned = redis.call('ZRANGEBYSCORE', index, '-inf', fmt(now), 'LIMIT', 0, 8)
        local present = false
        if redis.call('ZSCORE', index, request.scope) then
            present = true
            for _, member in ipairs(pruned) do if member == request.scope then present = false end end
        end
        if not present and redis.call('ZCARD', index) - #pruned >= max_scopes then
            cap_victim = redis.call('ZRANGE', index, #pruned, #pruned)[1]
        end
    end
    local sequence = next_revision()
    -- Phase B. Repairs first: they only move state toward absent.
    if repair then redis.call('DEL', order, deadlines, data, info) end
    if index_damaged then redis.call('DEL', index) end
    if epoch_damaged then redis.call('DEL', epoch_key) end
    if not epoch then
        redis.call('HSET', epoch_key, 'id', candidate)
        epoch = candidate
    end
    redis.call('ZADD', order, fmt(sequence), request.message)
    redis.call('ZADD', deadlines, fmt(now + request.replay_ttl), request.message)
    redis.call('HSET', data, request.message, frame)
    for i = 1, #victims, 128 do
        local chunk = {}
        for j = i, math.min(i + 127, #victims) do chunk[#chunk + 1] = victims[j] end
        redis.call('ZREM', order, unpack(chunk))
        redis.call('ZREM', deadlines, unpack(chunk))
        redis.call('HDEL', data, unpack(chunk))
    end
    redis.call('HSET', info, 'policy', policy, 'settings', settings, 'bytes', fmt(size + #frame), 'epoch', epoch)
    for _, key in ipairs({order, deadlines, data, info}) do redis.call('PEXPIRE', key, fmt(request.replay_ttl)) end
    if #pruned > 0 then redis.call('ZREM', index, unpack(pruned)) end
    local evicted = 0
    if cap_victim then
        if digest(cap_victim) then redis.call('DEL', scope_keys(cap_victim)) end
        redis.call('ZREM', index, cap_victim)
        evicted = 1
    end
    redis.call('ZADD', index, fmt(now + request.replay_ttl), request.scope)
    redis.call('PEXPIRE', index, fmt(request.replay_ttl))
    commit_metadata()
    if not request.has_room then redis.call('HSET', epoch_key, 'b:' .. request.channel, fmt(sequence)) end
    redis.call('PUBLISH', topic, head .. string.format(tail, epoch, fmt(sequence), fmt(previous_revision)))
    return {0, '{"epoch":"' .. epoch .. '","rev":' .. fmt(sequence) .. ',"prev_rev":' .. fmt(previous_revision) .. ',"evicted":' .. evicted .. ',"repaired":' .. tostring(repair) .. '}'}
end

-- history: a fresh read of the newest events, or a resume. Verdicts match the Go
-- constants: 0 not requested (a fresh read), 1 accepted, 2 not retained, 3 a
-- broadcast was appended after the position. A read never writes under scope: or
-- scopes: and never creates the epoch.
local function history_read()
    if not replay_request() or not digest(request.scope) or type(request.has_room) ~= 'boolean'
        or (request.has_room and not digest(request.whole_scope)) or not integer(request.count, 0, request.replay_messages)
        or type(request.resume) ~= 'string' or (request.resume ~= '' and not identity(request.resume)) then return {-1} end
    local resuming = request.resume ~= ''
    local function reply(epoch, verdict, state, whole_state, entries)
        local head_id, head_rev = '', 0
        if state and state.status == 'valid' and state.live > 0 then head_id, head_rev = state.head_id, state.head_rev end
        local whole_rev = head_rev
        if request.has_room then
            whole_rev = 0
            if whole_state and whole_state.status == 'valid' and whole_state.live > 0 then whole_rev = whole_state.head_rev end
        end
        local parts = {}
        for _, entry in ipairs(entries or {}) do
            parts[#parts + 1] = '{"id":"' .. entry.id .. '","rev":' .. fmt(entry.rev) .. ',"frame":' .. cjson.encode(entry.frame) .. '}'
        end
        commit_metadata()
        return {0, '{"epoch":"' .. epoch .. '","verdict":' .. verdict .. ',"head":"' .. head_id .. '","scope_rev":' .. fmt(head_rev) .. ',"whole_rev":' .. fmt(whole_rev) .. ',"entries":[' .. table.concat(parts, ',') .. ']}'}
    end
    local epoch = epoch_state()
    if not epoch then return reply('', resuming and 2 or 0, nil, nil, nil) end
    local settings = replay_settings()
    local state = scope_state(request.scope, epoch, settings)
    local whole_state = state
    if request.has_room then whole_state = scope_state(request.whole_scope, epoch, settings) end
    -- load returns the entries of one scope for the given ids and revisions, or
    -- nil when its order and data disagree although their counts are equal.
    local function load(hash, ids, revisions)
        if #ids == 0 then return {} end
        local _, _, data = scope_keys(hash)
        local frames = redis.call('HMGET', data, unpack(ids))
        local entries = {}
        for i, id in ipairs(ids) do
            if type(frames[i]) ~= 'string' or #frames[i] < 1 or #frames[i] > limits.frame_bytes or not identity(id) or not integer(revisions[i], 1, max_revision) then return nil end
            entries[i] = {id = id, rev = revisions[i], frame = frames[i]}
        end
        return entries
    end
    local function pairs_of(flat)
        local ids, revisions = {}, {}
        for i = 1, #flat, 2 do ids[#ids + 1] = flat[i]; revisions[#revisions + 1] = tonumber(flat[i + 1]) end
        return ids, revisions
    end
    local live = state.status == 'valid' and state.live > 0
    if resuming then
        local order, deadlines = scope_keys(request.scope)
        local position = live and redis.call('ZSCORE', order, request.resume)
        local deadline = position and redis.call('ZSCORE', deadlines, request.resume)
        if not position or not deadline or tonumber(deadline) <= now then return reply(epoch, 2, state, whole_state, nil) end
        local position_rev = tonumber(position)
        if request.has_room then
            local watermark = parse_uint(redis.call('HGET', epoch_key, 'b:' .. request.channel) or '0', max_revision)
            if not watermark or watermark > position_rev then return reply(epoch, 3, state, whole_state, nil) end
        end
        local ids, revisions = pairs_of(redis.call('ZRANGEBYSCORE', order, '(' .. fmt(position_rev), '+inf', 'WITHSCORES'))
        local entries = load(request.scope, ids, revisions)
        if not entries then return reply(epoch, 2, nil, nil, nil) end
        return reply(epoch, 1, state, whole_state, entries)
    end
    if request.count == 0 then return reply(epoch, 0, state, whole_state, nil) end
    -- Fresh: the live tail of the scope and, for a room, of the whole channel
    -- when a broadcast exists, merged by revision and cut to the newest count.
    local function tail_of(scope_state_value, hash)
        if scope_state_value.status ~= 'valid' or scope_state_value.live < 1 then return {} end
        local order = scope_keys(hash)
        local first = math.max(scope_state_value.expired, scope_state_value.count - request.count)
        local ids, revisions = pairs_of(redis.call('ZRANGE', order, first, -1, 'WITHSCORES'))
        return load(hash, ids, revisions)
    end
    local entries = tail_of(state, request.scope)
    if entries and request.has_room then
        -- An unreadable watermark counts as a broadcast: more is merged, never less.
        local broadcasts = parse_uint(redis.call('HGET', epoch_key, 'b:' .. request.channel) or '0', max_revision) or max_revision
        if broadcasts > 0 then
            local broadcast_entries = tail_of(whole_state, request.whole_scope)
            if not broadcast_entries then entries = nil else
                for _, entry in ipairs(broadcast_entries) do entries[#entries + 1] = entry end
                table.sort(entries, function(a, b) return a.rev < b.rev end)
                while #entries > request.count do table.remove(entries, 1) end
            end
        end
    end
    if not entries then return reply(epoch, 0, nil, nil, nil) end
    return reply(epoch, 0, state, whole_state, entries)
end

-- Only expired scores are pruned; there is no reset/namespace wipe operation.
redis.call('ZREMRANGEBYSCORE', connections, '-inf', now)
if request.op == 'check' then
    if history then
        -- The fan-out topic must be publishable: a Redis user that cannot publish
        -- stops a hub at its start.
        if not topic_valid(ARGV[6]) then return {-1} end
        if type(redis.acl_check_cmd) ~= 'function' or not redis.acl_check_cmd('PUBLISH', ARGV[6], 'x') then return {-7} end
    end
    commit_metadata();return {0}
end
if request.op == 'append' or request.op == 'history' then
    if not history then
        -- A namespace without history never appends or reads history.
        if request.replay_messages == 0 then commit_metadata(); return {0, '{"frames":[]}'} end
        return {-1}
    end
    if request.op == 'append' then return append_command() end
    return history_read()
end
if request.op == 'members' then
    local group = load_presence(request.scope)
    if bad then return {-1} end
    local snapshot = presence_snapshot(group, false)
    if not snapshot then return {-5} end
    return {0,snapshot}
end
local record = load_connection(request.connection)
if bad then return {-1} end
if request.op == 'open' then
    if record or live(request.connection) then return {-4} end
    if redis.call('ZCARD', connections) >= limits.connections then return {-3} end
    redis.call('HSET', connection_key(request.connection), 'owner', request.instance)
    redis.call('PEXPIRE', connection_key(request.connection), limits.ttl)
    redis.call('ZADD', connections, expiry, request.connection)
    -- The first open may create the connections set; always refresh expiry.
    changed = true
    commit_metadata();return {0}
end
local present = live(request.connection)
if bad then return {-1} end
if not record or not present then
    if request.op == 'close' or request.op == 'leave' then commit_metadata();return {0} end
    return {-4}
end
if record.owner ~= request.instance then return {-4} end
if request.op == 'touch' then
    -- Renewal touches only this connection's own entries instead of loading
    -- every member of each presence scope. A missing entry (for example an
    -- evicted key) is restored from the connection record.
    local renewals, restored = {}, false
    for scope, member in pairs(record.records) do
        if member.subject ~= '' then
            local key = subject_key(member.subject)
            if not kind(key, 'zset') then return {-1} end
            table.insert(renewals, key)
        end
        if member.presence then
            local leases, data = presence_keys(scope)
            if not kind(leases, 'zset') or not kind(data, 'hash') then return {-1} end
            local stored = redis.call('HGET', data, request.connection)
            if stored then
                local found = member_record(stored)
                if bad or found.subject ~= member.subject or found.data ~= member.data then return {-1} end
            else
                redis.call('HSET', data, request.connection, cjson.encode({subject=member.subject,presence=member.presence,data=member.data}))
                restored = true
            end
            table.insert(renewals, leases)
            redis.call('PEXPIRE', data, 2*limits.ttl)
        end
    end
    for _, key in ipairs(renewals) do redis.call('ZADD', key, expiry, request.connection);redis.call('PEXPIRE', key, 2*limits.ttl) end
    redis.call('PEXPIRE', record.key, limits.ttl);redis.call('ZADD', connections, expiry, request.connection)
    if restored then next_revision() end
    commit_metadata();return {0}
end
-- Loading a presence scope removes its expired entries, and a script has no
-- rollback: the revision of that removal is committed once the loaded state
-- passes validation, so a request that is refused after that, or that changes
-- no presence, still advances it.
local function commit_removal()
    if not next_revision() then return false end
    commit_metadata()
    return true
end
local groups, subjects = {}, {}
-- Validate every referenced structure before mutating a live connection.
for scope, member in pairs(record.records) do
    if member.subject ~= '' then
        subjects[member.subject]=prune_subject(member.subject)
        if not bad and not redis.call('ZSCORE',subjects[member.subject],request.connection) then bad=true end
    end
    if member.presence then
        groups[scope]=load_presence(scope)
        local found=groups[scope] and groups[scope].records[request.connection]
        if not found or found.subject~=member.subject or found.data~=member.data then bad=true end
    end
end
if bad then return {-1} end
for _, group in pairs(groups) do
    if group.pruned then
        if not commit_removal() then return {-5} end
        break
    end
end
if request.op == 'close' then
    if next(groups) and revision >= max_revision then return {-5} end
    for _, key in pairs(subjects) do redis.call('ZREM', key, request.connection) end
    for scope, _ in pairs(groups) do remove_presence(scope,request.connection) end
    if next(groups) then next_revision() end
    redis.call('DEL', record.key);redis.call('ZREM', connections,request.connection)
    commit_metadata();return {0}
end
if request.op == 'leave' then
    local prior = record.records[request.scope]
    if prior then
        if prior.presence then
            if revision >= max_revision then return {-5} end
            remove_presence(request.scope,request.connection)
            next_revision()
        end
        if prior.subject ~= '' then
            local remaining = false
            for scope, member in pairs(record.records) do if scope ~= request.scope and member.subject == prior.subject then remaining=true;break end end
            if not remaining then redis.call('ZREM', subjects[prior.subject], request.connection) end
        end
        redis.call('HDEL', record.key, request.scope)
    end
    commit_metadata();return {0}
end
if request.op == 'join' then
    local prior = record.records[request.scope]
    -- A retained record from a failed leave is a per-connection mismatch, not a
    -- namespace policy conflict: the hub releases it and joins again.
    if prior and (prior.subject ~= request.subject or prior.presence ~= request.presence or prior.data ~= request.data) then return {-6} end
    if not prior and record.count >= limits.subscriptions then return {-3} end
    local subject
    if request.subject ~= '' then
        subject=prune_subject(request.subject)
        if bad then return {-1} end
        if not redis.call('ZSCORE', subject, request.connection) and redis.call('ZCARD', subject) >= limits.subjects then return {-3} end
    end
    local group
    if request.presence then
        group=load_presence(request.scope)
        if bad then return {-1} end
        if not group.members[request.subject] and group.count >= limits.members then
            if group.pruned and not commit_removal() then return {-5} end
            return {-3}
        end
        if revision >= max_revision then return {-5} end
    end
    local encoded = cjson.encode({subject=request.subject,presence=request.presence,data=request.data})
    redis.call('HSET',record.key,request.scope,encoded)
    -- Admission uses the existing connection deadline, not a fresh lease. Only
    -- heartbeat renews ownership; a delayed join cannot extend a dead connection.
    local deadline=tonumber(redis.call('ZSCORE',connections,request.connection))
    if subject then redis.call('ZADD',subject,deadline,request.connection);redis.call('PEXPIRE',subject,2*limits.ttl) end
    if group then
        redis.call('ZADD',group.leases,deadline,request.connection);redis.call('HSET',group.data,request.connection,encoded)
        redis.call('PEXPIRE',group.leases,2*limits.ttl);redis.call('PEXPIRE',group.data,2*limits.ttl)
        group=load_presence(request.scope)
        if bad then return {-1} end
        local snapshot=presence_snapshot(group, true)
        if not snapshot then return {-5} end
        return {0,snapshot}
    end
    commit_metadata();return {0}
end
return {-1}
