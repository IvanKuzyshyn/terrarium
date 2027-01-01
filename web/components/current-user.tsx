"use client";

import { createContext, useContext } from "react";

// The logged-in user's name, so run views can tell whether the viewer may cancel a run.
export const CurrentUserContext = createContext<string>("");

export const useCurrentUser = () => useContext(CurrentUserContext);
