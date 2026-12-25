<?php

// Links to a method this file never names.
use App\Middleware\Admin;

class Kernel {
    protected $middlewareAliases = ['admin' => Admin::class];
}
