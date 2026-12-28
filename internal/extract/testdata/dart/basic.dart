import 'package:flutter/material.dart';
import 'package:shop/order.dart' as o;

export 'cart_item.dart';
part 'cart.g.dart';

typedef Orders = List<o.Order>;

const maxItems = 10;

enum Status { open, paid }

mixin Loud on Widget {
  void shout() => log('hey');
}

abstract class Cart<T extends o.Order> extends Store<T> with Loud implements Closer {
  Cart(this.pay, {Status first = Status.open}) : super(limit()) {
    load();
  }

  Cart.empty() : this(Payment());

  factory Cart.fromMap(Map<String, dynamic> map) => Cart.empty();

  static int limit() => maxItems;

  final Payment pay;
  late final Map<String, o.Order> _byId;

  int get total => _byId.values.length;

  @override
  Future<void> close() async {
    final order = await find('1');
    order.pay.charge();
    _byId.forEach((id, line) => line.ship());
  }

  Future<o.Order> find(String id);

  void _reset() {}
}

class CartPage extends StatefulWidget {
  final Cart cart;

  @override
  State<CartPage> createState() => _CartPageState();
}

class _CartPageState extends State<CartPage> {
  @override
  Widget build(BuildContext context) {
    return TextButton(
      onPressed: widget.cart.close,
      child: const Text('Close'),
    );
  }
}

extension Totals on Cart {
  int twice() => total * 2;
}

void main() {
  runApp(CartPage());
}
