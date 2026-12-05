# loki.nvim

Native Neovim plugin for Loki (`agentd`), connecting directly over Unix domain sockets or Windows named pipes using `vim.uv`.

## Installation (`lazy.nvim`)

```lua
{
  dir = "editors/nvim/loki.nvim",
  config = function()
    require("loki").setup()
  end,
}
```

## Commands
- `:LokiAttach [session_id]` — Create or attach to a session in a split buffer.
- `:LokiPrompt <prompt>` — Send a prompt to the active session.
- `:'<,'>LokiAskSelection [question]` — Send visual selection as context.
- `:LokiStatus` — Open floating daemon status window.
