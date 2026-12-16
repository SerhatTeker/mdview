-- Replaces bin/mdview with the release binary for release/VERSION, or one
-- built with Go when the download fails. lazy.nvim runs this file after every
-- install and update; with other plugin managers run it from the plugin dir:
--   nvim --headless -l build.lua
local root = vim.fn.fnamemodify(debug.getinfo(1, "S").source:sub(2), ":p:h")
local exe, err = dofile(root .. "/lua/mdview/binary.lua").install()
if not exe then
  error("mdview: " .. err, 0)
end
vim.notify("mdview: installed " .. exe)
