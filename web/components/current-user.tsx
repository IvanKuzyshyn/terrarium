"use client";

import { createContext, useContext } from "react";

// The logged-in user's name, so run views can tell whose run it is. What the viewer may do with it is in
// the run's allowed_actions.
export const CurrentUserContext = createContext<string>("");

export const useCurrentUser = () => useContext(CurrentUserContext);
