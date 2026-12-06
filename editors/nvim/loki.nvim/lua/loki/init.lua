-- loki.nvim: Native Neovim integration plugin for Loki (agentd)
local ipc = require("loki.ipc")

local M = {
  config = {
    socket_path = nil,
  },
  client = nil,
  session_id = nil,
  chat_buf = nil,
  active_tasks = 0,
  connected = false,
}

local function default_socket_path()
  if vim.env.LOKI_SOCKET_PATH and vim.env.LOKI_SOCKET_PATH ~= "" then
    return vim.env.LOKI_SOCKET_PATH
  end
  if vim.fn.executable("loki") == 1 then
    local out = vim.fn.system({ "loki", "socket-path" })
    if vim.v.shell_error == 0 then
      local trimmed = vim.trim(out)
      if trimmed ~= "" then
        return trimmed
      end
    end
  end
  if vim.fn.has("win32") == 1 then
    local user = vim.env.USERNAME or os.getenv("USERNAME") or "default"
    return string.format([[\\.\pipe\loki-agentd-%s]], user)
  end
  if vim.env.XDG_RUNTIME_DIR and vim.env.XDG_RUNTIME_DIR ~= "" then
    return vim.env.XDG_RUNTIME_DIR .. "/loki/agentd.sock"
  end
  return vim.fn.expand("~/.loki/agentd.sock")
end

local function append_chat(lines)
  if not M.chat_buf or not vim.api.nvim_buf_is_valid(M.chat_buf) then
    return
  end
  vim.bo[M.chat_buf].modifiable = true
  local count = vim.api.nvim_buf_line_count(M.chat_buf)
  vim.api.nvim_buf_set_lines(M.chat_buf, count, count, false, lines)
  vim.bo[M.chat_buf].modifiable = false
end

local function ensure_chat_split()
  if M.chat_buf and vim.api.nvim_buf_is_valid(M.chat_buf) then
    return M.chat_buf
  end
  vim.cmd("vsplit")
  local buf = vim.api.nvim_create_buf(false, true)
  vim.api.nvim_win_set_buf(0, buf)
  vim.bo[buf].buftype = "nofile"
  vim.bo[buf].filetype = "markdown"
  vim.bo[buf].modifiable = false
  M.chat_buf = buf
  return buf
end

function M.setup(opts)
  M.config = vim.tbl_deep_extend("force", {
    socket_path = default_socket_path(),
  }, opts or {})

  M.client = ipc.new(M.config.socket_path)
  M.client.on_state = function(state)
    M.connected = (state == "connected")
  end
  M.client.on_event = function(env)
    if env.method == "message.delta" and env.params and env.params.delta then
      append_chat(vim.split(env.params.delta, "\n", { plain = true }))
    elseif env.method == "tool.started" and env.params then
      M.active_tasks = M.active_tasks + 1
      append_chat({ "", "[tool] running " .. (env.params.tool or "") .. "..." })
    elseif env.method == "tool.completed" and env.params then
      M.active_tasks = math.max(0, M.active_tasks - 1)
      append_chat({ "[tool] " .. (env.params.tool or "") .. " done" })
    elseif env.method == "session.finished" then
      M.active_tasks = 0
      append_chat({ "", "---" })
    end
  end
end

function M.connect(cb)
  if not M.client then
    M.setup()
  end
  M.client:connect(function(err)
    if err then
      vim.notify("loki.nvim: IPC connect failed: " .. tostring(err), vim.log.levels.ERROR)
      return
    end
    M.connected = true
    if cb then cb() end
  end)
end

function M.attach(session_id)
  M.connect(function()
    ensure_chat_split()
    if session_id and session_id ~= "" then
      M.client:call("session.attach", { session_id = session_id, after_seq_id = 0 }, function(err, res)
        if err then
          vim.notify("loki.nvim: attach failed: " .. (err.message or ""), vim.log.levels.ERROR)
          return
        end
        M.session_id = res.session_id
        append_chat({ "# Attached to session " .. M.session_id, "" })
      end)
    else
      M.client:call("session.create", { working_dir = vim.fn.getcwd() }, function(err, res)
        if err then
          vim.notify("loki.nvim: create failed: " .. (err.message or ""), vim.log.levels.ERROR)
          return
        end
        M.session_id = res.session_id
        append_chat({ "# Session " .. M.session_id, "" })
      end)
    end
  end)
end

function M.prompt(text)
  if not M.session_id then
    M.attach("")
    vim.defer_fn(function() M.prompt(text) end, 150)
    return
  end
  append_chat({ "", "**You:** " .. text, "" })
  M.client:call("session.prompt", { session_id = M.session_id, prompt = text })
end

-- Send visual selection to Loki as inline code context.
function M.send_visual_selection(question)
  local start_pos = vim.fn.getpos("'<")
  local end_pos = vim.fn.getpos("'>")
  local lines = vim.api.nvim_buf_get_lines(0, start_pos[2] - 1, end_pos[2], false)
  local file = vim.api.nvim_buf_get_name(0)
  local context = string.format("File: %s:%d-%d\n```\n%s\n```\n%s",
    file, start_pos[2], end_pos[2], table.concat(lines, "\n"), question or "Review this selection.")
  M.prompt(context)
end

-- Apply agent-generated replacement lines directly into a Neovim buffer (preserving undo history).
function M.apply_diff(bufnr, start_line, end_line, replacement_lines)
  bufnr = bufnr or vim.api.nvim_get_current_buf()
  vim.api.nvim_buf_set_lines(bufnr, start_line - 1, end_line, false, replacement_lines)
end

-- Open a floating status window displaying daemon connection and session info.
function M.show_status()
  M.connect(function()
    M.client:call("daemon.status", nil, function(err, res)
      if err then
        vim.notify("loki.nvim: status failed: " .. (err.message or ""), vim.log.levels.ERROR)
        return
      end
      local lines = {
        " Loki Daemon Status ",
        " ------------------ ",
        string.format(" PID:      %s", tostring(res.pid)),
        string.format(" Uptime:   %ss", tostring(res.uptime_seconds)),
        string.format(" Sessions: %s", tostring(res.active_sessions)),
        string.format(" Clients:  %s", tostring(res.connected_clients)),
      }
      local buf = vim.api.nvim_create_buf(false, true)
      vim.api.nvim_buf_set_lines(buf, 0, -1, false, lines)
      vim.api.nvim_open_win(buf, true, {
        relative = "editor",
        width = 32,
        height = #lines,
        row = 2,
        col = math.max(0, vim.o.columns - 36),
        style = "minimal",
        border = "rounded",
      })
    end)
  end)
end

-- Statusline component showing Loki connection and background task count.
function M.statusline()
  if not M.connected then
    return ""
  end
  if M.active_tasks > 0 then
    return string.format("[Loki:%d running]", M.active_tasks)
  end
  return "[Loki:ready]"
end

return M
