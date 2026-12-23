export const auth = {
    signIn: {
        social: async (): Promise<{ error: null }> => ({ error: null }),
    },
    signOut: async (): Promise<void> => {},
};
