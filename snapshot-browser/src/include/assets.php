<?php
// Loads a page's styles/<name>.css and javascript/<name>.js, each once, as the tabs share one document. common.js
// always comes along. autov adds the file's time to the address, so the browser's cache never has an old one.
function sbLoadAssets(...$names) {
  static $loadedNames = [];
  $pluginPath = '/plugins/snapshot-browser';
  foreach (array_diff(['common', ...$names], $loadedNames) as $name) {
    $loadedNames[] = $name;
    $stylePath = "$pluginPath/styles/$name.css";
    $scriptPath = "$pluginPath/javascript/$name.js";
    if (is_file("/usr/local/emhttp$stylePath")) echo '<link type="text/css" rel="stylesheet" href="', autov($stylePath, true), "\">\n";
    if (is_file("/usr/local/emhttp$scriptPath")) echo '<script src="', autov($scriptPath, true), "\"></script>\n";
  }
}
