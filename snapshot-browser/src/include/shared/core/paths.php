<?php
// Where restored and new subvolumes, datasets and folders go.

// Give $folderPath the owner and mode of $srcPath.
function copyPermissions($folderPath, $srcPath) {
  $srcInfo = @stat($srcPath);
  if ($srcInfo) { chmod($folderPath, $srcInfo['mode'] & 07777); chown($folderPath, $srcInfo['uid']); chgrp($folderPath, $srcInfo['gid']); }
}

// Give $folderPath the owner and mode of an Unraid share.
function setSharePermissions($folderPath) { chmod($folderPath, 0777); chown($folderPath, 'nobody'); chgrp($folderPath, 'users'); }

// Make the folders above $relPath, each like the one in $srcRootPath, or like a share without it.
function makeParentFolders($rootPath, $relPath, $srcRootPath) {
  $subPath = '';
  foreach (array_slice(explode('/', $relPath), 0, -1) as $part) {
    $subPath .= "/$part";
    if (is_dir("$rootPath$subPath")) continue;
    if (!@mkdir("$rootPath$subPath", 0755)) failWithError("Cannot create $rootPath$subPath");
    if ($srcRootPath !== null) copyPermissions("$rootPath$subPath", "$srcRootPath$subPath");
    else setSharePermissions("$rootPath$subPath");
  }
}

// A hidden name to make something under, before it is renamed into place.
function makeTempPath($folderPath) { return "$folderPath/.".bin2hex(random_bytes(8)); }
// Such a hidden one, or a .rewrite: schedules leave both out.
function isUnfinished($relPath) { return (bool)preg_match('/((^|\/)\.[0-9a-f]{16}|\.rewrite)$/', $relPath); }

// Where "restore next to it" puts a copy. At the top of a pool it is hidden, so it is no share.
function restoredCopyPath($path, $rootPath, $isFolder) {
  if ($isFolder) return dirname($path) == $rootPath ? "$rootPath/.".basename($path) : "$path.restore";
  $baseName = basename($path); $dotPosition = strrpos($baseName, '.');
  return dirname($path).'/'.($dotPosition ? substr($baseName, 0, $dotPosition).'.restore'.substr($baseName, $dotPosition) : "$baseName.restore");
}
