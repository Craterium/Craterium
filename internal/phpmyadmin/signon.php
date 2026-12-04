<?php
// Written by Craterium (internal/phpmyadmin). The panel's gate calls this with
// a shared secret after it redeemed a one-time token; it stores one server's
// database credentials in the signon session phpMyAdmin reads. Browsers never
// reach it: the gate refuses the path, and without the secret it answers 404.
$secret = (string) getenv('CRATERIUM_SIGNON_SECRET');
$given = (string) ($_SERVER['HTTP_X_CRATERIUM_SIGNON'] ?? '');
if ($_SERVER['REQUEST_METHOD'] !== 'POST' || strlen($secret) < 32 || !hash_equals($secret, $given)) {
    http_response_code(404);
    exit;
}

session_set_cookie_params([
    'lifetime' => 0,
    'path' => '/',
    'httponly' => true,
    'samesite' => 'Lax',
    'secure' => ($_POST['secure'] ?? '') === '1',
]);
session_name('CrateriumSignon');
session_start();
session_regenerate_id(true);
$_SESSION['PMA_single_signon_user'] = (string) ($_POST['user'] ?? '');
$_SESSION['PMA_single_signon_password'] = (string) ($_POST['password'] ?? '');
$_SESSION['PMA_single_signon_host'] = (string) ($_POST['host'] ?? '');
$_SESSION['PMA_single_signon_port'] = (string) ($_POST['port'] ?? '');
$_SESSION['PMA_single_signon_HMAC_secret'] = bin2hex(random_bytes(32));
session_write_close();
http_response_code(204);
