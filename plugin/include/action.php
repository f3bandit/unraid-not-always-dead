<?php
/* Not Always Dead: the page's actions, passed to the notalwaysdead program.
 * Copyright (C) 2026 f3bandit. MIT License. */
header('Content-Type: application/json');
$bin = '/usr/local/emhttp/plugins/notalwaysdead/bin/notalwaysdead';
$reports = '/boot/config/plugins/notalwaysdead/reports';

function run($args) {
  global $bin;
  exec($bin . ' ' . implode(' ', array_map('escapeshellarg', $args)) . ' 2>&1', $o);
  return implode("\n", $o);
}
function serial($s) {
  $s = (string)$s;
  if (!preg_match('/^[A-Za-z0-9._-]{1,64}$/', $s)) { echo json_encode(['ok' => false, 'error' => 'Bad serial number.']); exit; }
  return $s;
}

switch ($_POST['do'] ?? '') {
  case 'list':    echo run(['list']); break;
  case 'reports': echo run(['reports']); break;
  case 'status':  echo run(['status', serial($_POST['serial'] ?? '')]); break;
  case 'stop':    echo run(['stop', serial($_POST['serial'] ?? '')]); break;
  case 'clear':   echo run(['clear', serial($_POST['serial'] ?? '')]); break;
  case 'start':
    if (($_POST['plan'] ?? '') !== 'check' && ($_POST['ack'] ?? '') !== '1') { echo json_encode(['ok' => false, 'error' => 'Tick the box to confirm you understand this writes to the drive.']); break; }
    echo run(['start', serial($_POST['serial'] ?? ''), (string)($_POST['plan'] ?? ''), (string)($_POST['fill'] ?? 'auto'),
              (string)(int)($_POST['span'] ?? 100), (string)($_POST['confirm'] ?? '')]);
    break;
  case 'report':  // one saved report, by file name
    $f = basename((string)($_POST['file'] ?? ''));
    if (!preg_match('/^[A-Za-z0-9._-]+\.json$/', $f) || !is_file("$reports/$f")) { echo json_encode(['ok' => false, 'error' => 'No such report.']); break; }
    $log = @file_get_contents("$reports/" . substr($f, 0, -5) . '.log');
    echo json_encode(['ok' => true, 'job' => json_decode(file_get_contents("$reports/$f"), true),
                      'log' => $log === false ? [] : array_slice(explode("\n", rtrim($log)), -400)]);
    break;
  default: echo json_encode(['ok' => false, 'error' => 'unknown action']);
}
