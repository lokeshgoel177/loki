if vim.g.loaded_loki_nvim then
  return
end
vim.g.loaded_loki_nvim = true

vim.api.nvim_create_user_command("LokiAttach", function(opts)
  require("loki").attach(opts.args)
end, { nargs = "?" })

vim.api.nvim_create_user_command("LokiPrompt", function(opts)
  require("loki").prompt(opts.args)
end, { nargs = "+" })

vim.api.nvim_create_user_command("LokiAskSelection", function(opts)
  require("loki").send_visual_selection(opts.args)
end, { range = true, nargs = "?" })

vim.api.nvim_create_user_command("LokiStatus", function()
  require("loki").show_status()
end, {})
