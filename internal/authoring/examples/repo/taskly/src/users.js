// The app's users, kept in memory: Taskly is a starter, not a product.
import { randomUUID } from 'node:crypto';

const byId = new Map();

export const users = {
  async create({ email }) {
    if (typeof email !== 'string' || !email.includes('@')) {
      throw Object.assign(new Error('a valid email is required'), { status: 400 });
    }
    const user = { id: randomUUID(), email };
    byId.set(user.id, user);
    return user;
  },
};
