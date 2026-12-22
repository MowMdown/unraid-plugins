<?php
// sb_assets loads a page's styles/<name>.css and javascript/<name>.js, each
// once: the tabs of the Snapshot Browser share one document. common.js comes
// with every page. Unraid's autov adds the file's time to the address, so an
// update is never served from the browser's cache.
function sb_assets(...$names) {
  static $loaded = [];
  $plugin = '/plugins/snapshot-browser';
  foreach (array_diff(['common', ...$names], $loaded) as $name) {
    $loaded[] = $name;
    $style = "$plugin/styles/$name.css";
    $script = "$plugin/javascript/$name.js";
    if (is_file("/usr/local/emhttp$style")) echo '<link type="text/css" rel="stylesheet" href="', autov($style, true), "\">\n";
    if (is_file("/usr/local/emhttp$script")) echo '<script src="', autov($script, true), "\"></script>\n";
  }
}
