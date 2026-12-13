if vim.g.loaded_mdview then
  return
end
vim.g.loaded_mdview = true

vim.api.nvim_create_user_command("MDView", function()
  require("mdview").open()
end, { desc = "Preview the current markdown buffer in the browser" })
