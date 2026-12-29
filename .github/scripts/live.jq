# Prints "pass", or the message of the refusal. The test list comes from the same checkout of
# main as the scripts.
def required:
  [.[] | .name as $test | .runs[] |
    if (.minutes | type != "number" or . <= 0 or . != floor) then error("minutes")
    elif .minutes <= 120 then $test + "/" + .name else empty end];

def check($keys):
  . as $record | split("\n") | map(split("\t")) |
  if .[0] != ["run","commit","digest","result","gone"] then error("header") else .[1:] end |
  map(.[0]) as $names |
  if ($keys | length == 0 or length != (unique | length)) or
     any(.[]; length != 5) or ($names | length != (unique | length)) or
     ($names - $keys) != [] then error("runs")
  elif ($keys - $names) != [] then "A required live run is missing."
  elif any(.[]; .[1] != $commit) then "A live result is for a different commit."
  elif any(.[]; .[2] != $digest) then "A live result is for a different digest."
  elif any(.[]; .[3] != "pass") then "A live run did not pass."
  elif any(.[]; .[4] | IN("evidence","cleanup") | not) then "A live run has no proof of cleanup."
  elif $pinned != "" and $record != $pinned then "The live record differs from the one at the start of this run."
  else "pass" end;

required as $keys |
if ($reply | length != 1) then error("reply")
elif ($reply[0] | .type != "file" or .url != $url or .path != $path) then "The live record is not from main."
elif $reply[0].encoding != "base64" then error("encoding")
else $reply[0].content | split("\n") | join("") | @base64d | rtrimstr("\n") | check($keys) end
