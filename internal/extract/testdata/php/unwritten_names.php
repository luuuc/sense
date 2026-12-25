<?php

// Links to methods this file never calls by name.
use App\Http\ShowHome;
use App\Jobs\SendInvoice;

Route::get('/', ShowHome::class);

class Checkout {
    public function close() {
        SendInvoice::dispatch();
    }
}
