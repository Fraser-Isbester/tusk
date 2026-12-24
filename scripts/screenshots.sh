#!/usr/bin/env bash
# Takes the site's screenshots: runs ./tusk --demo in xterm on a virtual display
# and saves the window as it is. Never redraw or recolor them by hand.
#
#   task site:screenshots     (needs xterm, Xvfb, xdotool, ImageMagick and the JetBrains Mono font)
set -euo pipefail
cd "$(dirname "$0")/.."

# shoot DISPLAY NAME COLUMNSxROWS STEP...   a step is seconds to wait, =text to type, or @Key to press
shoot() {
  local display=:$1 name=$2 size=$3 xvfb term window step
  shift 3
  Xvfb "$display" -screen 0 2800x2000x24 -dpi 192 >/dev/null 2>&1 &
  xvfb=$!
  sleep 1
  export DISPLAY=$display
  # +pc keeps bold black text black, as most terminals do.
  LC_ALL=C.UTF-8 TUSK_NO_SPLASH=1 COLORTERM=truecolor xterm -u8 +pc -tn xterm-256color \
    -fa 'JetBrains Mono' -fs 11 -bg black -fg gray85 -b 16 -bw 0 +sb \
    -geometry "$size+0+0" -e ./tusk --demo --demo-seed 1 &
  term=$!
  # shellcheck disable=SC2064 # expand now: these are locals
  trap "kill $term $xvfb 2>/dev/null || true" EXIT
  sleep 2
  window=$(xdotool search --class xterm | tail -n1)
  xdotool windowfocus "$window"
  for step in "$@"; do
    case $step in
      =*) xdotool type --delay 60 "${step#=}" ;;
      @*) xdotool key "${step#@}" ;;
      *) sleep "$step" ;;
    esac
  done
  import -window "$window" "site/src/assets/$name.png"
}

# The waits let the demo's scripted blocking chain and rule violations develop.
(shoot 91 queries 124x24 25) & a=$!
(shoot 95 queries-phone 56x30 25) & e=$!
(shoot 92 blocking 124x16 4 =:blocking @Return 18) & b=$!
(shoot 93 terminate 124x24 3 =:transactions @Return 3 =t 2) & c=$!
(shoot 94 maintenance 124x34 3 =:maintenance @Return 5) & d=$!
wait $a && wait $b && wait $c && wait $d && wait $e
