def fixed($base): if test("\\A(https://|#)[^\\s<>]+\\z") then .
  elif test("\\A\\w[\\w./-]*(#[\\w-]+)?\\z") and (contains("..") | not) then $base + .
  else error("unknown link") end;
def links: if test("^[ \\t>]*\\[[^\\]]+\\]:|\\b(href|src)\\s*="; "i") then error("unknown link")
  else gsub("(?<image>!\\[[^\\]]*)?\\]\\((?<to>[^)]*)\\)";
    . as $m | "\($m.image // "")](\($m.to | fixed(if $m.image then $images else $files end)))") end;
# A code block stays as it is.
reduce (split("\n")[]) as $line ({code: false, lines: []};
  if $line | test("^\\s*```") then .code |= not | .lines += [$line]
  elif .code then .lines += [$line]
  else .lines += [$line | links] end)
| if .code then error("open code block") else .lines | join("\n") end
