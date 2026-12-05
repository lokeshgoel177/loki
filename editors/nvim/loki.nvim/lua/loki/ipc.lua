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
    pipe:read_start(function(rerr, chunk)
      if rerr or not chunk then
        self:close()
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
        local cb = self.pending[env.id]
        self.pending[env.id] = nil
        vim.schedule(function() cb(env.error, env.result) end)
      elseif env.method and self.on_event then
        vim.schedule(function() self.on_event(env) end)
      end
    end
  end
end

function Client:call(method, params, cb)
  if not self.pipe then
    if cb then cb({ message = "not connected to agentd" }, nil) end
    return
  end

  self.next_id = self.next_id + 1
  local id = "nvim-" .. tostring(self.next_id)
  if cb then
    self.pending[id] = cb
  end

  local body = vim.json.encode({
    jsonrpc = "2.0",
    id = id,
    method = method,
    params = params,
  })
  self.pipe:write(encode_u32_be(#body) .. body)
end

function Client:close()
  if self.pipe then
    pcall(function() self.pipe:read_stop() end)
    pcall(function() self.pipe:close() end)
    self.pipe = nil
  end
end

return M
