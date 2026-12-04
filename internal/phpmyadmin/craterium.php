<?php
// Written by Craterium (internal/phpmyadmin). phpMyAdmin is opened from the
// panel only: the panel's gate signs the browser in with one server's own
// database user (signon), and this config allows nothing else.
$cfg['blowfish_secret'] = (string) getenv('CRATERIUM_BLOWFISH');

$cfg['Servers'] = [];
$cfg['Servers'][1] = [
    'auth_type' => 'signon',
    'SignonSession' => 'CrateriumSignon',
    'SignonURL' => '/craterium/expired',
    'LogoutURL' => '/craterium/logout',
    'host' => 'localhost', // replaced by the signon session's host
    'compress' => false,
    'AllowRoot' => false,
    'AllowNoPassword' => false,
    'hide_db' => '^(information_schema|performance_schema|mysql|sys)$',
];
$cfg['ServerDefault'] = 1;
$cfg['AllowArbitraryServer'] = false;

// short sessions; the cookie must survive the redirect from the panel
$cfg['LoginCookieValidity'] = 1800;
$cfg['LoginCookieStore'] = 0;
$cfg['LoginCookieDeleteAll'] = true;
$cfg['CookieSameSite'] = 'Lax';

$cfg['VersionCheck'] = false;
$cfg['SendErrorReports'] = 'never';
$cfg['ShowPhpInfo'] = false;
$cfg['ShowServerInfo'] = false;
$cfg['ShowCreateDb'] = false;
$cfg['ShowChgPassword'] = false;
$cfg['PmaNoRelation_DisableWarning'] = true;
$cfg['TempDir'] = '/tmp';
