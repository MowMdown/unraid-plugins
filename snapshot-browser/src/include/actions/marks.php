<?php
// Marks for the file browser: what is a dataset, subvolume or snapshot in the
// folder shown, and what its Action menu offers there. Included by actions.php
// before any pool is picked: the engine finds the pool the folder is on.
$marks = engine_or_fail(['marks', (string)($_POST['path'] ?? ''), ...(isset($_POST['pool']) ? [(string)$_POST['pool']] : [])], false);
$marks->remotes = (object)($marks->pool === '' ? [] : remote_targets($marks->fs));
reply($marks);
