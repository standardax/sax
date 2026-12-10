// Orders, kept in memory for the example.
const orders = new Map();

export function placeOrder(id, email, totalCents) {
  const order = { id, email, totalCents, placedAt: new Date().toISOString() };
  orders.set(id, order);
  return order;
}

export function getOrder(id) {
  return orders.get(id);
}
