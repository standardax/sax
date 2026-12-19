// POST /signup: creates the user from the address in the request body.
import { users } from './users.js';

/**
 * Signs a user up and answers with the new user's ID.
 */
export async function signup(req, res) {
  const user = await users.create({ email: req.body.email });
  res.status(201).json({ id: user.id });
}
