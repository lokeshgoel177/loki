-- Direct length-prefixed JSON-RPC 2.0 IPC client for agentd using libuv (vim.uv).
local M = {}

local uv = vim.uv or vim.loop

local function encode_u32_be(n)
  local b1 = math.floor(n / 16777216) % 256
  local b2 = math.floor(n / 65536) % 256
  local b3 = math.floor(n / 256) % 256
  local b4 = n % 256
  return string.char(b1, b2, b3, b4)
end

local function decode_u32_be(s)
  local b1, b2, b3, b4 = s:byte(1, 4)
  return ((b1 * 256 + b2) * 256 + b3) * 256 + b4
end

local Client = {}
Client.__index = Client

function M.new(socket_path)
  return setmetatable({
    socket_path = socket_path,
    pipe = nil,
    buf = "",
    next_id = 0,
    pending = {},
    on_event = nil,
    on_state = nil,
    disposed = false,
    reconnect_attempt = 0,
    reconnect_timer = nil,
    ping_timer = nil,
  }, Client)
end

function Client:connect(cb)
  if self.pipe then
    if cb then cb(nil) end
    return
  end

  local pipe = uv.new_pipe(false)
  pipe:connect(self.socket_path, function(err)
    if err then
      pipe:close()
      if cb then vim.schedule(function() cb(err) end) end
      return
    end

    self.pipe = pipe
    self.reconnect_attempt = 0
    if self.reconnect_timer then
      self.reconnect_timer:stop()
      self.reconnect_timer:close()
      self.reconnect_timer = nil
    end
    self:_start_heartbeat()
    if self.on_state then
      vim.schedule(function() self.on_state("connected") end)
    end
    pipe:read_start(function(rerr, chunk)
      if rerr or not chunk then
        self:close(false)
        return
      end
      self.buf = self.buf .. chunk
      self:_drain_frames()
    end)

    if cb then vim.schedule(function() cb(nil) end) end
  end)
end

function Client:_drain_frames()
  while #self.buf >= 4 do
    local frame_len = decode_u32_be(self.buf:sub(1, 4))
    if #self.buf < 4 + frame_len then
      return
    end
    local payload = self.buf:sub(5, 4 + frame_len)
    self.buf = self.buf:sub(5 + frame_len)

    local ok, env = pcall(vim.json.decode, payload)
    if ok and type(env) == "table" then
      if env.id and env.id ~= "" and self.pending[env.id] then
        local entry = self.pending[env.id]
        self.pending[env.id] = nil
        if entry.timer then
          entry.timer:stop()
          entry.timer:close()
        end
        vim.schedule(function() entry.cb(env.error, env.result) end)
      elseif env.method and self.on_event then
        vim.schedule(function() self.on_event(env) end)
      end
    end
  end
end

function Client:call(method, params, cb, timeout_ms)
  if not self.pipe then
    if cb then cb({ message = "not connected to agentd" }, nil) end
    return
  end

  self.next_id = self.next_id + 1
  local id = "nvim-" .. tostring(self.next_id)
  if cb then
    local entry = { cb = cb, timer = nil }
    local ms = timeout_ms or 15000
    if ms > 0 then
      local t = uv.new_timer()
      t:start(ms, 0, function()
        t:stop()
        t:close()
        if self.pending[id] then
          self.pending[id] = nil
          vim.schedule(function() cb({ message = "RPC timeout: " .. method }, nil) end)
        end
      end)
      entry.timer = t
    end
    self.pending[id] = entry
  end

  local body = vim.json.encode({
    jsonrpc = "2.0",
    id = id,
    method = method,
    params = params,
  })
  self.pipe:write(encode_u32_be(#body) .. body)
end

function Client:_start_heartbeat()
  if self.ping_timer then
    self.ping_timer:stop()
    self.ping_timer:close()
    self.ping_timer = nil
  end
  local t = uv.new_timer()
  t:start(15000, 15000, function()
    if not self.pipe or self.disposed then
      return
    end
    self:call("ping", nil, function(err)
      if err and self.pipe then
        self:close(false)
      end
    end, 3000)
  end)
  self.ping_timer = t
end

function Client:_schedule_reconnect()
  if self.disposed or self.reconnect_timer then
    return
  end
  local delay = math.min(500 * (2 ^ self.reconnect_attempt), 15000)
  self.reconnect_attempt = self.reconnect_attempt + 1
  if self.on_state then
    vim.schedule(function() self.on_state("reconnecting") end)
  end
  local t = uv.new_timer()
  t:start(delay, 0, function()
    t:stop()
    t:close()
    self.reconnect_timer = nil
    if not self.disposed and not self.pipe then
      self:connect(function(err)
        if err and not self.disposed then
          self:_schedule_reconnect()
        end
      end)
    end
  end)
  self.reconnect_timer = t
end

function Client:close(intentional)
  if intentional then
    self.disposed = true
  end
  if self.ping_timer then
    self.ping_timer:stop()
    self.ping_timer:close()
    self.ping_timer = nil
  end
  if self.pipe then
    pcall(function() self.pipe:read_stop() end)
    pcall(function() self.pipe:close() end)
    self.pipe = nil
  end
  for id, entry in pairs(self.pending) do
    self.pending[id] = nil
    if entry.timer then
      entry.timer:stop()
      entry.timer:close()
    end
    if entry.cb then
      vim.schedule(function() entry.cb({ message = "IPC connection closed" }, nil) end)
    end
  end
  if self.on_state then
    vim.schedule(function() self.on_state("disconnected") end)
  end
  if not intentional and not self.disposed then
    self:_schedule_reconnect()
  end
end

return M
